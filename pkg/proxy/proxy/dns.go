// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/google/oss-rebuild/pkg/proxy/netlog"
	"golang.org/x/net/dns/dnsmessage"
)

const (
	// DefaultDNSUpstream is the fallback upstream resolver for ProxyDNS.
	DefaultDNSUpstream = "8.8.8.8:53"
	// Empirical bound: 5s covers upstream resolution and idle TCP client reads without stalling teardown.
	dnsTimeout = 5 * time.Second
	// RFC 6891 section 6.2.5 recommends 4096 bytes for EDNS0 UDP payloads.
	maxUDPDNSPacket = 4096
	// Empirical bounds to cap concurrent goroutines and per-connection work while serving parallel builds.
	maxDNSUDPInflight = 64
	maxDNSTCPConns    = 64
	maxDNSTCPQueries  = 64
	// RFC 6761 section 6.3 loopback responses use a short local TTL.
	localhostDNSTTL = 60
)

func resolveUpstreamDNS(configured string) string {
	if configured == "" {
		return DefaultDNSUpstream
	}
	if host, port, err := net.SplitHostPort(configured); err == nil {
		if port == "" {
			return net.JoinHostPort(host, "53")
		}
		return configured
	}
	host := configured
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return net.JoinHostPort(host, "53")
}

// ProxyDNS serves a UDP and TCP DNS proxy on addr that logs queries, refuses
// internal hostnames, and forwards external queries to the trusted upstream.
func (t *TransparentProxyService) ProxyDNS(addr string) {
	udpConn, err := net.ListenPacket("udp", addr)
	if err != nil {
		log.Fatalf("Error listening for UDP DNS connections - %v", err)
	}
	tcpLn, err := net.Listen("tcp", addr)
	if err != nil {
		udpConn.Close()
		log.Fatalf("Error listening for TCP DNS connections - %v", err)
	}
	t.startDNS(udpConn, tcpLn).Wait()
}

func (t *TransparentProxyService) startDNS(udpConn net.PacketConn, tcpLn net.Listener) *sync.WaitGroup {
	upstream := resolveUpstreamDNS(t.upstreamDNS)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	// Start both loops via wg.Go before registering shutdown so wg.Add never races with wg.Wait.
	wg.Go(func() { t.serveTCPDNS(ctx, tcpLn, upstream, &wg) })
	wg.Go(func() { t.serveUDPDNS(ctx, udpConn, upstream, &wg) })
	t.mx.Lock()
	t.shutdownFuncs = append(t.shutdownFuncs, func(shutCtx context.Context) error {
		cancel()
		udpErr := udpConn.Close()
		if errors.Is(udpErr, net.ErrClosed) {
			udpErr = nil
		}
		tcpErr := tcpLn.Close()
		if errors.Is(tcpErr, net.ErrClosed) {
			tcpErr = nil
		}
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-shutCtx.Done():
			return shutCtx.Err()
		case <-done:
			return cmp.Or(udpErr, tcpErr)
		}
	})
	t.mx.Unlock()
	return &wg
}

// backoffWait sleeps with exponential backoff (5ms to 1s) matching net/http.Server.Serve.
// It returns false if ctx is canceled before the delay elapses.
func backoffWait(ctx context.Context, delay *time.Duration) bool {
	*delay = min(max(*delay*2, 5*time.Millisecond), time.Second)
	timer := time.NewTimer(*delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (t *TransparentProxyService) serveUDPDNS(ctx context.Context, conn net.PacketConn, upstream string, wg *sync.WaitGroup) {
	sem := make(chan struct{}, maxDNSUDPInflight)
	buf := make([]byte, maxUDPDNSPacket)
	var tempDelay time.Duration
	for {
		n, clientAddr, err := conn.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			log.Printf("Error reading UDP DNS packet - %v", err)
			if !backoffWait(ctx, &tempDelay) {
				return
			}
			continue
		}
		tempDelay = 0
		raw := append([]byte(nil), buf[:n]...)
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		wg.Go(func() {
			defer func() { <-sem }()
			resp, err := t.handleDNSQuery(ctx, raw, "udp", upstream)
			if err != nil {
				log.Printf("Error handling UDP DNS query from %s: %v", clientAddr, err)
				return
			}
			if _, err := conn.WriteTo(resp, clientAddr); err != nil && !errors.Is(err, net.ErrClosed) {
				log.Printf("Error writing UDP DNS response to %s: %v", clientAddr, err)
			}
		})
	}
}

func (t *TransparentProxyService) serveTCPDNS(ctx context.Context, ln net.Listener, upstream string, wg *sync.WaitGroup) {
	sem := make(chan struct{}, maxDNSTCPConns)
	var tempDelay time.Duration
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			log.Printf("Error accepting TCP DNS connection - %v", err)
			if !backoffWait(ctx, &tempDelay) {
				return
			}
			continue
		}
		tempDelay = 0
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			c.Close()
			return
		}
		wg.Go(func() {
			defer func() { <-sem }()
			defer c.Close()
			stop := context.AfterFunc(ctx, func() { c.Close() })
			defer stop()
			t.handleTCPDNSConn(ctx, c, upstream)
		})
	}
}

func (t *TransparentProxyService) handleTCPDNSConn(ctx context.Context, c net.Conn, upstream string) {
	c.SetDeadline(time.Now().Add(dnsTimeout))
	for range maxDNSTCPQueries {
		raw, err := readDNSFrame(c, maxUDPDNSPacket)
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				log.Printf("Error reading TCP DNS query from %s: %v", c.RemoteAddr(), err)
			}
			return
		}
		resp, err := t.handleDNSQuery(ctx, raw, "tcp", upstream)
		if err != nil {
			log.Printf("Error handling TCP DNS query from %s: %v", c.RemoteAddr(), err)
			return
		}
		if err := writeDNSFrame(c, resp); err != nil {
			if !errors.Is(err, net.ErrClosed) {
				log.Printf("Error writing TCP DNS response to %s: %v", c.RemoteAddr(), err)
			}
			return
		}
	}
}

func readDNSFrame(r io.Reader, maxLen int) ([]byte, error) {
	var length uint16
	if err := binary.Read(r, binary.BigEndian, &length); err != nil {
		return nil, err
	}
	if length == 0 || int(length) > maxLen {
		return nil, fmt.Errorf("invalid TCP DNS message length %d", length)
	}
	raw := make([]byte, length)
	if _, err := io.ReadFull(r, raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func writeDNSFrame(w io.Writer, msg []byte) error {
	if len(msg) > math.MaxUint16 {
		return fmt.Errorf("TCP DNS message exceeds maximum length (%d bytes)", len(msg))
	}
	frame := make([]byte, 2+len(msg))
	binary.BigEndian.PutUint16(frame[:2], uint16(len(msg)))
	copy(frame[2:], msg)
	_, err := w.Write(frame)
	return err
}

func isLocalhostDNSName(qName string) bool {
	return qName == "localhost" || strings.HasSuffix(qName, ".localhost")
}

func isInternalDNSName(qName string) bool {
	if !strings.Contains(qName, ".") {
		return true
	}
	// Block cloud metadata, reverse DNS, and local-network suffixes.
	if qName == "metadata.goog" {
		return true
	}
	for _, suffix := range []string{"internal", "arpa", "local", "localdomain"} {
		if qName == suffix || strings.HasSuffix(qName, "."+suffix) {
			return true
		}
	}
	return false
}

func (t *TransparentProxyService) handleDNSQuery(ctx context.Context, raw []byte, proto, upstream string) ([]byte, error) {
	var p dnsmessage.Parser
	hdr, err := p.Start(raw)
	if err != nil {
		return nil, err
	}
	if hdr.Response {
		return nil, errors.New("unexpected DNS response packet")
	}
	if hdr.OpCode != 0 {
		return buildDNSErrorResponse(hdr, nil, dnsmessage.RCodeNotImplemented)
	}
	// RFC 1035 section 4.1.1 places QDCOUNT in bytes 4..5 of the 12-byte header.
	qdCount := binary.BigEndian.Uint16(raw[4:6])
	if qdCount != 1 {
		return buildDNSErrorResponse(hdr, nil, dnsmessage.RCodeFormatError)
	}
	q, err := p.Question()
	if err != nil {
		return buildDNSErrorResponse(hdr, nil, dnsmessage.RCodeFormatError)
	}
	questions := []dnsmessage.Question{q}
	if q.Class != dnsmessage.ClassINET {
		return buildDNSErrorResponse(hdr, questions, dnsmessage.RCodeRefused)
	}
	qName := strings.TrimSuffix(strings.ToLower(q.Name.String()), ".")
	qType := strings.TrimPrefix(q.Type.String(), "Type")
	if !t.skipLogging {
		t.mx.Lock()
		t.networkLog.DNSRequests = append(t.networkLog.DNSRequests, netlog.DNSRequestLog{
			Name: qName,
			Type: qType,
			Time: time.Now(),
		})
		t.mx.Unlock()
	}
	if isLocalhostDNSName(qName) {
		return buildLocalhostDNSResponse(hdr, q)
	}
	if isInternalDNSName(qName) {
		log.Printf("DNS query for internal host %s (%s) refused", qName, qType)
		return buildDNSErrorResponse(hdr, questions, dnsmessage.RCodeNameError)
	}
	resp, err := forwardDNSQuery(ctx, raw, proto, upstream)
	if err != nil {
		log.Printf("Error forwarding %s DNS query to %s: %v", proto, upstream, err)
		return buildDNSErrorResponse(hdr, questions, dnsmessage.RCodeServerFailure)
	}
	return resp, nil
}

func forwardDNSQuery(ctx context.Context, raw []byte, proto, upstream string) ([]byte, error) {
	conn, err := (&net.Dialer{Timeout: dnsTimeout}).DialContext(ctx, proto, upstream)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetDeadline(time.Now().Add(dnsTimeout))
	var resp []byte
	if proto == "tcp" {
		if err := writeDNSFrame(conn, raw); err != nil {
			return nil, err
		}
		resp, err = readDNSFrame(conn, math.MaxUint16)
		if err != nil {
			return nil, err
		}
	} else {
		if _, err := conn.Write(raw); err != nil {
			return nil, err
		}
		buf := make([]byte, maxUDPDNSPacket)
		n, err := conn.Read(buf)
		if err != nil {
			return nil, err
		}
		resp = buf[:n]
	}
	if len(resp) < 2 || len(raw) < 2 || resp[0] != raw[0] || resp[1] != raw[1] {
		return nil, errors.New("mismatched DNS transaction ID")
	}
	return resp, nil
}

func buildLocalhostDNSResponse(hdr dnsmessage.Header, q dnsmessage.Question) ([]byte, error) {
	msg := dnsmessage.Message{
		Header: dnsmessage.Header{
			ID:                 hdr.ID,
			Response:           true,
			Authoritative:      true,
			OpCode:             hdr.OpCode,
			RecursionDesired:   hdr.RecursionDesired,
			RecursionAvailable: true,
			RCode:              dnsmessage.RCodeSuccess,
		},
		Questions: []dnsmessage.Question{q},
	}
	resHdr := dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: dnsmessage.ClassINET, TTL: localhostDNSTTL}
	switch q.Type {
	case dnsmessage.TypeA:
		msg.Answers = []dnsmessage.Resource{{Header: resHdr, Body: &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}}}}
	case dnsmessage.TypeAAAA:
		msg.Answers = []dnsmessage.Resource{{Header: resHdr, Body: &dnsmessage.AAAAResource{AAAA: [16]byte{15: 1}}}}
	}
	return msg.Pack()
}

func buildDNSErrorResponse(hdr dnsmessage.Header, questions []dnsmessage.Question, rcode dnsmessage.RCode) ([]byte, error) {
	return (&dnsmessage.Message{
		Header: dnsmessage.Header{
			ID:                 hdr.ID,
			Response:           true,
			OpCode:             hdr.OpCode,
			RecursionDesired:   hdr.RecursionDesired,
			RecursionAvailable: true,
			RCode:              rcode,
		},
		Questions: questions,
	}).Pack()
}

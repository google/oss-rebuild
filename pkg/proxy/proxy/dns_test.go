// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"context"
	"math"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/net/dns/dnsmessage"
)

// listenUDPAndTCP binds an ephemeral TCP port and then binds UDP on the same
// address, retrying if the port is already bound for UDP. Holding the TCP
// listener open avoids TOCTOU races on Linux, macOS, and Windows.
func listenUDPAndTCP(t *testing.T) (net.PacketConn, net.Listener) {
	t.Helper()
	for range 32 {
		tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("Listen TCP: %v", err)
		}
		udpConn, err := net.ListenPacket("udp", tcpLn.Addr().String())
		if err == nil {
			return udpConn, tcpLn
		}
		tcpLn.Close()
	}
	t.Fatal("failed to bind matching UDP and TCP ephemeral port after 32 attempts")
	return nil, nil
}

type fakeDNSOpts struct {
	answerIP    [4]byte
	truncateUDP bool
}

type fakeDNS struct {
	addr    string
	hits    atomic.Int32
	tcpHits atomic.Int32
	mu      sync.Mutex
	names   []string
}

func (f *fakeDNS) queries() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.names)
}

func startFakeUpstreamDNS(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	f := startFakeDNS(t, fakeDNSOpts{answerIP: [4]byte{93, 184, 216, 34}})
	return f.addr, &f.hits
}

func startFakeDNS(t *testing.T, opts fakeDNSOpts) *fakeDNS {
	t.Helper()
	udpConn, tcpLn := listenUDPAndTCP(t)
	t.Cleanup(func() {
		udpConn.Close()
		tcpLn.Close()
	})
	f := &fakeDNS{addr: tcpLn.Addr().String()}
	makeResp := func(raw []byte, truncate bool) []byte {
		var p dnsmessage.Parser
		hdr, err := p.Start(raw)
		if err != nil {
			return nil
		}
		questions, err := p.AllQuestions()
		if err != nil || len(questions) == 0 {
			return nil
		}
		f.hits.Add(1)
		f.mu.Lock()
		f.names = append(f.names, questions[0].Name.String())
		f.mu.Unlock()
		msg := &dnsmessage.Message{
			Header: dnsmessage.Header{
				ID:                 hdr.ID,
				Response:           true,
				Truncated:          truncate,
				RecursionDesired:   hdr.RecursionDesired,
				RecursionAvailable: true,
				RCode:              dnsmessage.RCodeSuccess,
			},
			Questions: questions,
		}
		if !truncate && questions[0].Type == dnsmessage.TypeA {
			msg.Answers = []dnsmessage.Resource{{
				Header: dnsmessage.ResourceHeader{
					Name:  questions[0].Name,
					Type:  dnsmessage.TypeA,
					Class: dnsmessage.ClassINET,
					TTL:   60,
				},
				Body: &dnsmessage.AResource{A: opts.answerIP},
			}}
		}
		out, _ := msg.Pack()
		return out
	}
	go func() {
		buf := make([]byte, maxUDPDNSPacket)
		for {
			n, addr, err := udpConn.ReadFrom(buf)
			if err != nil {
				return
			}
			if resp := makeResp(buf[:n], opts.truncateUDP); resp != nil {
				_, _ = udpConn.WriteTo(resp, addr)
			}
		}
	}()
	go func() {
		for {
			c, err := tcpLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				raw, err := readDNSFrame(c, maxUDPDNSPacket)
				if err != nil {
					return
				}
				f.tcpHits.Add(1)
				if resp := makeResp(raw, false); resp != nil {
					_ = writeDNSFrame(c, resp)
				}
			}(c)
		}
	}()
	return f
}

func startTestDNSProxy(t *testing.T, svc *TransparentProxyService) (string, string) {
	t.Helper()
	udpConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket UDP: %v", err)
	}
	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		udpConn.Close()
		t.Fatalf("Listen TCP: %v", err)
	}
	svc.startDNS(udpConn, tcpLn)
	t.Cleanup(func() {
		if err := svc.Shutdown(context.Background()); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})
	return udpConn.LocalAddr().String(), tcpLn.Addr().String()
}

func buildTestDNSQuery(t *testing.T, hdr dnsmessage.Header, questions ...dnsmessage.Question) []byte {
	t.Helper()
	raw, err := (&dnsmessage.Message{Header: hdr, Questions: questions}).Pack()
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	return raw
}

func sendUDPQuery(t *testing.T, addr string, raw []byte) (dnsmessage.Header, []dnsmessage.Resource) {
	t.Helper()
	c, err := net.DialTimeout("udp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("Dial UDP: %v", err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Write(raw); err != nil {
		t.Fatalf("Write UDP: %v", err)
	}
	buf := make([]byte, maxUDPDNSPacket)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatalf("Read UDP: %v", err)
	}
	return parseDNSResponse(t, buf[:n])
}

func sendTCPQuery(t *testing.T, addr string, raw []byte) (dnsmessage.Header, []dnsmessage.Resource) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("Dial TCP: %v", err)
	}
	defer c.Close()
	return sendTCPQueryOnConn(t, c, raw)
}

func sendTCPQueryOnConn(t *testing.T, c net.Conn, raw []byte) (dnsmessage.Header, []dnsmessage.Resource) {
	t.Helper()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	if err := writeDNSFrame(c, raw); err != nil {
		t.Fatalf("Write TCP: %v", err)
	}
	resp, err := readDNSFrame(c, math.MaxUint16)
	if err != nil {
		t.Fatalf("Read TCP: %v", err)
	}
	return parseDNSResponse(t, resp)
}

func parseDNSResponse(t *testing.T, raw []byte) (dnsmessage.Header, []dnsmessage.Resource) {
	t.Helper()
	var p dnsmessage.Parser
	hdr, err := p.Start(raw)
	if err != nil {
		t.Fatalf("Parse response header: %v", err)
	}
	if err := p.SkipAllQuestions(); err != nil {
		t.Fatalf("SkipAllQuestions: %v", err)
	}
	answers, err := p.AllAnswers()
	if err != nil {
		t.Fatalf("AllAnswers: %v", err)
	}
	return hdr, answers
}

func TestResolveUpstreamDNS(t *testing.T) {
	tests := []struct {
		name       string
		configured string
		want       string
	}{
		{name: "EmptyUsesDefault", configured: "", want: "8.8.8.8:53"},
		{name: "HostAndPort", configured: "8.8.8.8:5353", want: "8.8.8.8:5353"},
		{name: "IPv4WithoutPort", configured: "8.8.8.8", want: "8.8.8.8:53"},
		{name: "IPv4EmptyPort", configured: "8.8.8.8:", want: "8.8.8.8:53"},
		{name: "IPv6WithPort", configured: "[::1]:5353", want: "[::1]:5353"},
		{name: "IPv6WithoutBrackets", configured: "::1", want: "[::1]:53"},
		{name: "IPv6BracketedWithoutPort", configured: "[::1]", want: "[::1]:53"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveUpstreamDNS(tc.configured); got != tc.want {
				t.Errorf("resolveUpstreamDNS(%q) = %q, want %q", tc.configured, got, tc.want)
			}
		})
	}
}

func TestProxyDNS(t *testing.T) {
	upstreamAddr, upstreamHits := startFakeUpstreamDNS(t)
	proxySvc := NewTransparentProxyService(NewTransparentProxyServer(false), nil, DisabledMode, TransparentProxyServiceOpts{
		UpstreamDNS: upstreamAddr,
	})
	udpAddr, tcpAddr := startTestDNSProxy(t, &proxySvc)
	tests := []struct {
		name            string
		proto           string
		qName           string
		qType           dnsmessage.Type
		wantRCode       dnsmessage.RCode
		wantUpstreamHit bool
		wantBody        dnsmessage.ResourceBody
	}{
		{
			name:            "ExternalUDP",
			proto:           "udp",
			qName:           "allowed.example.com.",
			qType:           dnsmessage.TypeA,
			wantRCode:       dnsmessage.RCodeSuccess,
			wantUpstreamHit: true,
			wantBody:        &dnsmessage.AResource{A: [4]byte{93, 184, 216, 34}},
		},
		{
			name:            "ExternalTCP",
			proto:           "tcp",
			qName:           "allowed.example.com.",
			qType:           dnsmessage.TypeA,
			wantRCode:       dnsmessage.RCodeSuccess,
			wantUpstreamHit: true,
			wantBody:        &dnsmessage.AResource{A: [4]byte{93, 184, 216, 34}},
		},
		{
			name:            "LocalhostA",
			proto:           "udp",
			qName:           "localhost.",
			qType:           dnsmessage.TypeA,
			wantRCode:       dnsmessage.RCodeSuccess,
			wantUpstreamHit: false,
			wantBody:        &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}},
		},
		{
			name:            "LocalhostAAAA",
			proto:           "udp",
			qName:           "localhost.",
			qType:           dnsmessage.TypeAAAA,
			wantRCode:       dnsmessage.RCodeSuccess,
			wantUpstreamHit: false,
			wantBody:        &dnsmessage.AAAAResource{AAAA: [16]byte{15: 1}},
		},
		{
			name:            "SubdomainLocalhostA",
			proto:           "tcp",
			qName:           "sub.localhost.",
			qType:           dnsmessage.TypeA,
			wantRCode:       dnsmessage.RCodeSuccess,
			wantUpstreamHit: false,
			wantBody:        &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}},
		},
		{
			name:            "LocalhostNonAddressType",
			proto:           "udp",
			qName:           "localhost.",
			qType:           dnsmessage.TypeTXT,
			wantRCode:       dnsmessage.RCodeSuccess,
			wantUpstreamHit: false,
		},
		{
			name:            "InternalMetadataGoogle",
			proto:           "udp",
			qName:           "metadata.google.internal.",
			qType:           dnsmessage.TypeA,
			wantRCode:       dnsmessage.RCodeNameError,
			wantUpstreamHit: false,
		},
		{
			name:            "InternalMetadataGoog",
			proto:           "udp",
			qName:           "metadata.goog.",
			qType:           dnsmessage.TypeA,
			wantRCode:       dnsmessage.RCodeNameError,
			wantUpstreamHit: false,
		},
		{
			name:            "InternalSingleLabel",
			proto:           "udp",
			qName:           "proxy.",
			qType:           dnsmessage.TypeA,
			wantRCode:       dnsmessage.RCodeNameError,
			wantUpstreamHit: false,
		},
		{
			name:            "InternalReverseArpa",
			proto:           "udp",
			qName:           "254.169.254.169.in-addr.arpa.",
			qType:           dnsmessage.TypeA,
			wantRCode:       dnsmessage.RCodeNameError,
			wantUpstreamHit: false,
		},
		{
			name:            "InternalMDNSLocal",
			proto:           "udp",
			qName:           "printer.local.",
			qType:           dnsmessage.TypeA,
			wantRCode:       dnsmessage.RCodeNameError,
			wantUpstreamHit: false,
		},
		{
			name:            "InternalLocaldomain",
			proto:           "udp",
			qName:           "host.localdomain.",
			qType:           dnsmessage.TypeA,
			wantRCode:       dnsmessage.RCodeNameError,
			wantUpstreamHit: false,
		},
		{
			name:            "InternalRootZone",
			proto:           "udp",
			qName:           ".",
			qType:           dnsmessage.TypeA,
			wantRCode:       dnsmessage.RCodeNameError,
			wantUpstreamHit: false,
		},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			before := upstreamHits.Load()
			raw := buildTestDNSQuery(t, dnsmessage.Header{ID: uint16(i + 1), RecursionDesired: true}, dnsmessage.Question{
				Name:  dnsmessage.MustNewName(tc.qName),
				Type:  tc.qType,
				Class: dnsmessage.ClassINET,
			})
			var hdr dnsmessage.Header
			var answers []dnsmessage.Resource
			if tc.proto == "tcp" {
				hdr, answers = sendTCPQuery(t, tcpAddr, raw)
			} else {
				hdr, answers = sendUDPQuery(t, udpAddr, raw)
			}
			if hdr.RCode != tc.wantRCode {
				t.Fatalf("RCode = %v, want %v", hdr.RCode, tc.wantRCode)
			}
			gotHit := upstreamHits.Load() > before
			if gotHit != tc.wantUpstreamHit {
				t.Errorf("upstream hit = %v, want %v", gotHit, tc.wantUpstreamHit)
			}
			if tc.wantBody == nil {
				if len(answers) != 0 {
					t.Errorf("answers = %v, want empty", answers)
				}
				return
			}
			if len(answers) != 1 {
				t.Fatalf("len(answers) = %d, want 1", len(answers))
			}
			if diff := cmp.Diff(tc.wantBody, answers[0].Body); diff != "" {
				t.Errorf("answer body mismatch (-want +got):\n%s", diff)
			}
		})
	}
	proxySvc.mx.Lock()
	var gotLogs []string
	for _, entry := range proxySvc.networkLog.DNSRequests {
		gotLogs = append(gotLogs, entry.Name+"/"+entry.Type)
	}
	proxySvc.mx.Unlock()
	wantLogs := []string{
		"allowed.example.com/A",
		"allowed.example.com/A",
		"localhost/A",
		"localhost/AAAA",
		"sub.localhost/A",
		"localhost/TXT",
		"metadata.google.internal/A",
		"metadata.goog/A",
		"proxy/A",
		"254.169.254.169.in-addr.arpa/A",
		"printer.local/A",
		"host.localdomain/A",
		"/A",
	}
	if diff := cmp.Diff(wantLogs, gotLogs); diff != "" {
		t.Errorf("recorded DNSRequests mismatch (-want +got):\n%s", diff)
	}
}

func TestProxyDNSWireValidation(t *testing.T) {
	upstreamAddr, upstreamHits := startFakeUpstreamDNS(t)
	proxySvc := NewTransparentProxyService(NewTransparentProxyServer(false), nil, DisabledMode, TransparentProxyServiceOpts{
		UpstreamDNS: upstreamAddr,
		SkipLogging: true,
	})
	udpAddr, _ := startTestDNSProxy(t, &proxySvc)
	exampleQ := dnsmessage.Question{
		Name:  dnsmessage.MustNewName("example.com."),
		Type:  dnsmessage.TypeA,
		Class: dnsmessage.ClassINET,
	}
	tests := []struct {
		name      string
		hdr       dnsmessage.Header
		questions []dnsmessage.Question
		wantRCode dnsmessage.RCode
	}{
		{
			name:      "NonQueryOpCode",
			hdr:       dnsmessage.Header{ID: 1, OpCode: 2, RecursionDesired: true},
			questions: []dnsmessage.Question{exampleQ},
			wantRCode: dnsmessage.RCodeNotImplemented,
		},
		{
			name:      "ZeroQuestions",
			hdr:       dnsmessage.Header{ID: 2, RecursionDesired: true},
			wantRCode: dnsmessage.RCodeFormatError,
		},
		{
			name:      "MultipleQuestions",
			hdr:       dnsmessage.Header{ID: 3, RecursionDesired: true},
			questions: []dnsmessage.Question{exampleQ, exampleQ},
			wantRCode: dnsmessage.RCodeFormatError,
		},
		{
			name: "NonINClass",
			hdr:  dnsmessage.Header{ID: 4, RecursionDesired: true},
			questions: []dnsmessage.Question{{
				Name:  dnsmessage.MustNewName("version.bind."),
				Type:  dnsmessage.TypeTXT,
				Class: dnsmessage.ClassCHAOS,
			}},
			wantRCode: dnsmessage.RCodeRefused,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildTestDNSQuery(t, tc.hdr, tc.questions...)
			hdr, _ := sendUDPQuery(t, udpAddr, raw)
			if hdr.RCode != tc.wantRCode {
				t.Errorf("RCode = %v, want %v", hdr.RCode, tc.wantRCode)
			}
		})
	}
	t.Run("TruncatedQuestionBody", func(t *testing.T) {
		raw := buildTestDNSQuery(t, dnsmessage.Header{ID: 5, RecursionDesired: true}, exampleQ)
		hdr, _ := sendUDPQuery(t, udpAddr, raw[:14])
		if hdr.RCode != dnsmessage.RCodeFormatError {
			t.Errorf("RCode = %v, want RCodeFormatError", hdr.RCode)
		}
	})
	if got := upstreamHits.Load(); got != 0 {
		t.Errorf("upstream hits = %d, want 0", got)
	}
}

func TestProxyDNSSkipLogging(t *testing.T) {
	upstreamAddr, _ := startFakeUpstreamDNS(t)
	proxySvc := NewTransparentProxyService(NewTransparentProxyServer(false), nil, DisabledMode, TransparentProxyServiceOpts{
		UpstreamDNS: upstreamAddr,
		SkipLogging: true,
	})
	udpAddr, _ := startTestDNSProxy(t, &proxySvc)
	raw := buildTestDNSQuery(t, dnsmessage.Header{ID: 1, RecursionDesired: true}, dnsmessage.Question{
		Name:  dnsmessage.MustNewName("example.com."),
		Type:  dnsmessage.TypeA,
		Class: dnsmessage.ClassINET,
	})
	hdr, _ := sendUDPQuery(t, udpAddr, raw)
	if hdr.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("RCode = %v, want RCodeSuccess", hdr.RCode)
	}
	proxySvc.mx.Lock()
	gotLogs := len(proxySvc.networkLog.DNSRequests)
	proxySvc.mx.Unlock()
	if gotLogs != 0 {
		t.Errorf("recorded DNSRequests = %d, want 0", gotLogs)
	}
}

func TestProxyDNSShutdownClosesIdleTCP(t *testing.T) {
	upstreamAddr, _ := startFakeUpstreamDNS(t)
	proxySvc := NewTransparentProxyService(NewTransparentProxyServer(false), nil, DisabledMode, TransparentProxyServiceOpts{
		UpstreamDNS: upstreamAddr,
		SkipLogging: true,
	})
	udpConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket UDP: %v", err)
	}
	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		udpConn.Close()
		t.Fatalf("Listen TCP: %v", err)
	}
	proxySvc.startDNS(udpConn, tcpLn)
	c, err := net.DialTimeout("tcp", tcpLn.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("Dial TCP: %v", err)
	}
	defer c.Close()
	// Completing one query guarantees the connection is accepted and waiting on the next read.
	raw := buildTestDNSQuery(t, dnsmessage.Header{ID: 1, RecursionDesired: true}, dnsmessage.Question{
		Name:  dnsmessage.MustNewName("example.com."),
		Type:  dnsmessage.TypeA,
		Class: dnsmessage.ClassINET,
	})
	if hdr, _ := sendTCPQueryOnConn(t, c, raw); hdr.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("RCode = %v, want RCodeSuccess", hdr.RCode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := proxySvc.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown with idle TCP connection failed: %v", err)
	}
	if err := proxySvc.Shutdown(ctx); err != nil {
		t.Fatalf("second Shutdown failed: %v", err)
	}
}

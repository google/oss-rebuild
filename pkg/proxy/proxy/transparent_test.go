// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/oss-rebuild/pkg/proxy/cert"
	"github.com/google/oss-rebuild/pkg/proxy/policy"
)

func TestApplyNetworkPolicy(t *testing.T) {
	tests := []struct {
		name     string
		mode     PolicyMode
		policy   policy.Policy
		url      string
		wantResp int
	}{
		{
			name: "EnforcementMode passes compliant request through",
			mode: EnforcementMode,
			policy: policy.Policy{
				AnyOf: []policy.Rule{
					policy.URLMatchRule{
						Host:      "host.com",
						HostMatch: policy.FullMatch,
						Path:      "/path",
						PathMatch: policy.PrefixMatch,
					},
				},
			},
			url:      "https://host.com/path/with/compliance",
			wantResp: http.StatusOK,
		},
		{
			name: "EnforcementMode rejects non-compliant request",
			mode: EnforcementMode,
			policy: policy.Policy{
				AnyOf: []policy.Rule{
					policy.URLMatchRule{
						Host:      "host.com",
						HostMatch: policy.FullMatch,
						Path:      "/path",
						PathMatch: policy.PrefixMatch,
					},
				},
			},
			url:      "https://host.com/non/compliant/path",
			wantResp: http.StatusForbidden,
		},
		{
			name: "DisabledMode passes compliant request through",
			mode: DisabledMode,
			policy: policy.Policy{
				AnyOf: []policy.Rule{
					policy.URLMatchRule{
						Host:      "host.com",
						HostMatch: policy.FullMatch,
						Path:      "/path",
						PathMatch: policy.PrefixMatch,
					},
				},
			},
			url:      "https://host.com/path/with/compliance",
			wantResp: http.StatusOK,
		},
		{
			name: "DisabledMode passes non-compliant request through",
			mode: DisabledMode,
			policy: policy.Policy{
				AnyOf: []policy.Rule{
					policy.URLMatchRule{
						Host:      "host.com",
						HostMatch: policy.FullMatch,
						Path:      "/path",
						PathMatch: policy.PrefixMatch,
					},
				},
			},
			url:      "https://host.com/non/compliant/path",
			wantResp: http.StatusOK,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			proxyService := NewTransparentProxyService(NewTransparentProxyServer(false), nil, tc.mode, TransparentProxyServiceOpts{
				Policy:      &tc.policy,
				SkipLogging: true,
			})
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)

			_, gotResp := proxyService.ApplyNetworkPolicy(req, nil)
			// nil response means request allowed through proxy. Assume 200 status.
			if gotResp == nil && tc.wantResp != http.StatusOK {
				t.Errorf("ApplyNetworkPolicy returned an unexpected response code %v, want %v", http.StatusOK, tc.wantResp)
			}
			if gotResp != nil && tc.wantResp != gotResp.StatusCode {
				t.Errorf("ApplyNetworkPolicy returned an unexpected response code %v, want %v", gotResp.StatusCode, tc.wantResp)
			}
		})
	}
}

func TestPolicyEndpoint(t *testing.T) {
	preservedPolicy := policy.Policy{
		AnyOf: []policy.Rule{
			&policy.URLMatchRule{
				Host:      "host.com",
				Path:      "/path",
				PathMatch: policy.PrefixMatch,
			},
		},
	}
	tests := []struct {
		name          string
		initialPolicy policy.Policy
		method        string
		body          []byte
		wantPolicy    policy.Policy
		wantResp      int
	}{
		{
			name:       "Empty PUT request creates empty policy",
			method:     http.MethodPut,
			body:       []byte(`{}`),
			wantPolicy: policy.Policy{},
			wantResp:   http.StatusOK,
		},
		{
			name:   "Valid PUT request updates Policy",
			method: http.MethodPut,
			body: []byte(`{
				"Policy": {
					"AnyOf": [
						{
							"host": "host.com",
							"path": "/path",
							"matchPathBy": "prefix",
							"ruleType": "URLMatchRule"
						}
					]
				}
			}`),
			wantPolicy: preservedPolicy,
			wantResp:   http.StatusOK,
		},
		{
			name:          "PUT request without rule_type returns StatusBadRequest and preserves policy",
			initialPolicy: preservedPolicy,
			method:        http.MethodPut,
			body: []byte(`{
				"Policy": {
					"AnyOf": [
						{
							"host": "host.com",
							"path": "/path",
							"matchPathBy": "prefix"
						}
					]
				}
			}`),
			wantPolicy: preservedPolicy,
			wantResp:   http.StatusBadRequest,
		},
		{
			name:          "PUT request with non-string ruleType returns StatusBadRequest and preserves policy",
			initialPolicy: preservedPolicy,
			method:        http.MethodPut,
			body: []byte(`{
				"Policy": {
					"AnyOf": [
						{
							"host": "host.com",
							"ruleType": 123
						}
					]
				}
			}`),
			wantPolicy: preservedPolicy,
			wantResp:   http.StatusBadRequest,
		},
		{
			name:          "Empty PUT request resets policy",
			initialPolicy: preservedPolicy,
			method:        http.MethodPut,
			body:          []byte(`{}`),
			wantPolicy:    policy.Policy{},
			wantResp:      http.StatusOK,
		},
		{
			name:       "HEAD request returns StatusMethodNotAllowed",
			method:     http.MethodHead,
			body:       []byte(`{}`),
			wantPolicy: policy.Policy{},
			wantResp:   http.StatusMethodNotAllowed,
		},
		{
			name:       "POST request returns StatusMethodNotAllowed",
			method:     http.MethodPost,
			body:       []byte(`{}`),
			wantPolicy: policy.Policy{},
			wantResp:   http.StatusMethodNotAllowed,
		},
		{
			name:       "PATCH request returns StatusMethodNotAllowed",
			method:     http.MethodPatch,
			body:       []byte(`{}`),
			wantPolicy: policy.Policy{},
			wantResp:   http.StatusMethodNotAllowed,
		},
		{
			name:       "DELETE request returns StatusMethodNotAllowed",
			method:     http.MethodDelete,
			body:       []byte(`{}`),
			wantPolicy: policy.Policy{},
			wantResp:   http.StatusMethodNotAllowed,
		},
		{
			name:       "CONNECT request returns StatusMethodNotAllowed",
			method:     http.MethodConnect,
			body:       []byte(`{}`),
			wantPolicy: policy.Policy{},
			wantResp:   http.StatusMethodNotAllowed,
		},
		{
			name:       "OPTIONS request returns StatusMethodNotAllowed",
			method:     http.MethodOptions,
			body:       []byte(`{}`),
			wantPolicy: policy.Policy{},
			wantResp:   http.StatusMethodNotAllowed,
		},
		{
			name:       "TRACE request returns StatusMethodNotAllowed",
			method:     http.MethodTrace,
			body:       []byte(`{}`),
			wantPolicy: policy.Policy{},
			wantResp:   http.StatusMethodNotAllowed,
		},
	}
	policy.RegisterRule("URLMatchRule", func() policy.Rule { return &policy.URLMatchRule{} })

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			initPolicy := tc.initialPolicy
			proxyService := NewTransparentProxyService(NewTransparentProxyServer(false), nil, "enforce", TransparentProxyServiceOpts{
				Policy: &initPolicy,
			})
			mux := http.NewServeMux()
			mux.HandleFunc("/policy", proxyService.policyHandler)
			server := httptest.NewServer(mux)
			defer server.Close()
			req, err := http.NewRequest(tc.method, server.URL+"/policy", bytes.NewBuffer(tc.body))
			if err != nil {
				t.Errorf("Error creating request: %v", err)
			}
			req.Header.Set("Content-Type", "application/json")
			client := &http.Client{}
			resp, err := client.Do(req)
			if err != nil {
				t.Errorf("Error making request: %v", err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != tc.wantResp {
				t.Errorf("Request returned unexpected response code. got %v, want %v", resp.StatusCode, tc.wantResp)
			}

			if len(proxyService.Policy.AnyOf) != len(tc.wantPolicy.AnyOf) {
				t.Errorf("Policy length does not match. got %d, want %d", len(proxyService.Policy.AnyOf), len(tc.wantPolicy.AnyOf))
			}

			for i := range proxyService.Policy.AnyOf {
				if !reflect.DeepEqual(proxyService.Policy.AnyOf[i], tc.wantPolicy.AnyOf[i]) {
					t.Errorf("Difference at index %d: %v vs %v", i, proxyService.Policy.AnyOf[i], tc.wantPolicy.AnyOf[i])
				}
			}
		})
	}
}

func TestProxyTLSShutdownWaitsForConnections(t *testing.T) {
	// ProxyTLS listens on its own, so reserve a free port for it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	proxyService := NewTransparentProxyService(NewTransparentProxyServer(false), nil, DisabledMode, TransparentProxyServiceOpts{SkipLogging: true})
	go proxyService.ProxyTLS(addr)
	dial := func() net.Conn {
		for range 100 {
			if c, err := net.Dial("tcp", addr); err == nil {
				return c
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("Dial %s failed", addr)
		return nil
	}
	// idle never sends a ClientHello, so its serveTLS stays in flight.
	idle := dial()
	defer idle.Close()
	// serveTLS closes SNI-less handshakes and accepts are FIFO, so once the
	// probe fails, idle has been accepted.
	probe := dial()
	defer probe.Close()
	probe.SetDeadline(time.Now().Add(3 * time.Second))
	if err := tls.Client(probe, &tls.Config{InsecureSkipVerify: true}).Handshake(); err == nil {
		t.Fatal("SNI-less handshake succeeded")
	}
	done := make(chan error, 1)
	go func() { done <- proxyService.Shutdown(context.Background()) }()
	select {
	case err := <-done:
		t.Fatalf("Shutdown returned %v with a connection in flight", err)
	case <-time.After(100 * time.Millisecond):
	}
	idle.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Shutdown did not return after the in-flight connection closed")
	}
}

func TestServeTLS(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	ca := cert.GenerateCA()
	ConfigureGoproxyCA(ca)
	p := NewTransparentProxyServer(false)
	// The httptest cert covers example.com, so dial upstream for it.
	p.Tr = upstream.Client().Transport.(*http.Transport).Clone()
	p.Tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	proxyService := NewTransparentProxyService(p, ca, DisabledMode, TransparentProxyServiceOpts{SkipLogging: true})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dc := new(deadlineConn)
	go func() {
		if c, err := ln.Accept(); err == nil {
			dc.Conn = c
			proxyService.serveTLS(dc)
		}
	}()
	roots := x509.NewCertPool()
	roots.AddCert(ca.Leaf)
	conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{ServerName: "example.com", RootCAs: roots})
	if err != nil {
		t.Fatalf("TLS handshake through proxy: %v", err)
	}
	defer conn.Close()
	req, err := http.NewRequest(http.MethodGet, "https://example.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := req.Write(conn); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, err := io.ReadAll(resp.Body); err != nil || string(body) != "ok" {
		t.Errorf("body = %q, %v, want %q", body, err, "ok")
	}
	if got := dc.readDeadlines(); len(got) < 2 || got[0].IsZero() || !got[1].IsZero() {
		t.Errorf("read deadlines = %v, want a ClientHello deadline then a reset", got)
	}
}

func TestServeTLSClosesOnBadClientHello(t *testing.T) {
	proxyService := NewTransparentProxyService(NewTransparentProxyServer(false), nil, DisabledMode, TransparentProxyServiceOpts{SkipLogging: true})
	server, client := net.Pipe()
	defer client.Close()
	dc := &deadlineConn{Conn: server}
	served := make(chan struct{})
	go func() {
		defer close(served)
		proxyService.serveTLS(dc)
	}()
	if _, err := client.Write([]byte("GET / HTTP/1.1\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	client.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := client.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("Read after a bad ClientHello = %v, want io.EOF", err)
	}
	<-served
	if got := dc.readDeadlines(); len(got) != 1 || got[0].IsZero() {
		t.Errorf("read deadlines = %v, want only the ClientHello deadline", got)
	}
}

// deadlineConn records the read deadlines set on a conn.
type deadlineConn struct {
	net.Conn
	mx        sync.Mutex
	deadlines []time.Time
}

func (c *deadlineConn) SetReadDeadline(t time.Time) error {
	c.mx.Lock()
	c.deadlines = append(c.deadlines, t)
	c.mx.Unlock()
	return c.Conn.SetReadDeadline(t)
}

func (c *deadlineConn) readDeadlines() []time.Time {
	c.mx.Lock()
	defer c.mx.Unlock()
	return slices.Clone(c.deadlines)
}

func TestRejectUnhandledConnectPort(t *testing.T) {
	srv := httptest.NewServer(NewTransparentProxyServer(false))
	defer srv.Close()
	// An unrejected CONNECT dials its target before replying, so the target
	// must be live for the reject case to see a 200.
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer backend.Close()
	for _, tc := range []struct {
		name       string
		target     string
		wantReject bool
	}{
		{name: "RejectUnhandledPort", target: backend.Addr().String(), wantReject: true},
		{name: "AllowHTTPSPort", target: "127.0.0.1:443", wantReject: false},
		{name: "AllowIPv6HTTPPort", target: "[::1]:80", wantReject: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatalf("Dial: %v", err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(3 * time.Second))
			if _, err := c.Write([]byte("CONNECT " + tc.target + " HTTP/1.1\r\nHost: " + tc.target + "\r\n\r\n")); err != nil {
				t.Fatalf("Write: %v", err)
			}
			resp, err := http.ReadResponse(bufio.NewReader(c), nil)
			if err == nil {
				defer resp.Body.Close()
			}
			if tc.wantReject {
				if err == nil && resp.StatusCode == http.StatusOK {
					t.Fatalf("CONNECT %s = 200 OK, want rejection", tc.target)
				}
				return
			}
			if err != nil {
				t.Fatalf("CONNECT %s error = %v, want 200 OK", tc.target, err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("CONNECT %s = %d, want 200 OK", tc.target, resp.StatusCode)
			}
		})
	}
}

func TestIsPublicAddr(t *testing.T) {
	tests := []struct {
		name string
		addr string
		want bool
	}{
		{name: "LoopbackIPv4", addr: "127.0.0.1", want: false},
		{name: "LoopbackIPv6", addr: "::1", want: false},
		{name: "UnspecifiedIPv4", addr: "0.0.0.0", want: false},
		{name: "ThisNetworkIPv4", addr: "0.0.0.1", want: false},
		{name: "UnspecifiedIPv6", addr: "::", want: false},
		{name: "MetadataLinkLocal", addr: "169.254.169.254", want: false},
		{name: "LinkLocalIPv6", addr: "fe80::1", want: false},
		{name: "ZonedLinkLocalIPv6", addr: "fe80::1%eth0", want: false},
		{name: "ZonedMappedPublic", addr: "::ffff:8.8.8.8%eth0", want: false},
		{name: "Private10", addr: "10.0.0.1", want: false},
		{name: "Private172", addr: "172.18.0.2", want: false},
		{name: "Private192", addr: "192.168.10.2", want: false},
		{name: "UniqueLocalIPv6", addr: "fc00::1", want: false},
		{name: "CGNAT", addr: "100.64.0.1", want: false},
		{name: "Benchmarking", addr: "198.18.0.1", want: false},
		{name: "TestNet1", addr: "192.0.2.1", want: false},
		{name: "MulticastIPv4", addr: "224.0.0.1", want: false},
		{name: "ReservedIPv4", addr: "240.0.0.1", want: false},
		{name: "MappedMetadata", addr: "::ffff:169.254.169.254", want: false},
		{name: "MappedPrivate", addr: "::ffff:10.0.0.1", want: false},
		{name: "NAT64Metadata", addr: "64:ff9b::169.254.169.254", want: false},
		{name: "SixToFourPrivate", addr: "2002:a00:1::1", want: false},
		{name: "Teredo", addr: "2001:0:4136:e378:8000:63bf:3fff:fdd2", want: false},
		{name: "DocIPv6", addr: "2001:db8::1", want: false},
		{name: "DocIPv6RFC9637", addr: "3fff::1", want: false},
		{name: "PublicIPv4", addr: "8.8.8.8", want: true},
		{name: "PublicIPv4Example", addr: "93.184.216.34", want: true},
		{name: "MappedPublicIPv4", addr: "::ffff:8.8.8.8", want: true},
		{name: "PublicIPv6Cloudflare", addr: "2606:4700:4700::1111", want: true},
		{name: "PublicIPv6Google", addr: "2001:4860:4860::8888", want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isPublicAddr(netip.MustParseAddr(tc.addr)); got != tc.want {
				t.Errorf("isPublicAddr(%q) = %v, want %v", tc.addr, got, tc.want)
			}
		})
	}
}

func TestRejectNonPublicDial(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}
	proxySrv := NewTransparentProxyServer(false)
	for _, tc := range []struct {
		name   string
		rawURL string
	}{
		{name: "LiveLoopbackServer", rawURL: srv.URL + "/policy"},
		{name: "LocalhostHostname", rawURL: "http://localhost:" + port + "/policy"},
		{name: "MetadataIPv4", rawURL: "http://169.254.169.254/computeMetadata/v1/"},
		{name: "MappedMetadataIPv6", rawURL: "http://[::ffff:169.254.169.254]/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, tc.rawURL, nil)
			if err != nil {
				t.Fatalf("NewRequest(%q): %v", tc.rawURL, err)
			}
			_, err = proxySrv.Tr.RoundTrip(req)
			if !errors.Is(err, errNonPublicAddr) {
				t.Errorf("RoundTrip(%q) err = %v, want %v", tc.rawURL, err, errNonPublicAddr)
			}
			if strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "::1") || strings.Contains(err.Error(), "169.254.169.254") {
				t.Errorf("RoundTrip(%q) error leaked resolved non-public IP: %q", tc.rawURL, err.Error())
			}
		})
	}
	if got := hits.Load(); got != 0 {
		t.Errorf("loopback server received %d requests, want 0", got)
	}
}

func TestRejectDisallowedPort(t *testing.T) {
	upstream := startFakeDNS(t, fakeDNSOpts{answerIP: [4]byte{10, 0, 0, 1}})
	svc := NewTransparentProxyService(NewTransparentProxyServer(false), nil, DisabledMode, TransparentProxyServiceOpts{
		SkipLogging: true,
		UpstreamDNS: upstream.addr,
	})
	for _, tc := range []struct {
		name   string
		rawURL string
	}{
		{name: "PublicIPv4SSH", rawURL: "http://93.184.216.34:22/"},
		{name: "PublicIPv6SSH", rawURL: "http://[2606:4700:4700::1111]:22/"},
		{name: "HostnameAltHTTP", rawURL: "http://example.com:8080/"},
		{name: "HostnameAltHTTPS", rawURL: "https://example.com:8443/"},
		{name: "HostnameDNS", rawURL: "http://example.com:53/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, tc.rawURL, nil)
			if err != nil {
				t.Fatalf("NewRequest(%q): %v", tc.rawURL, err)
			}
			_, err = svc.Proxy.Tr.RoundTrip(req)
			if !errors.Is(err, errForbiddenPort) {
				t.Errorf("RoundTrip(%q) err = %v, want %v", tc.rawURL, err, errForbiddenPort)
			}
		})
	}
	if got := upstream.queries(); len(got) != 0 {
		t.Errorf("upstream DNS received unexpected queries for disallowed ports: %v", got)
	}
	t.Run("TransparentAndExplicitProxyRejectHostPort", func(t *testing.T) {
		srv := httptest.NewServer(svc.Proxy)
		defer srv.Close()
		for _, tc := range []struct {
			name   string
			rawReq string
		}{
			{name: "TransparentHostHeader", rawReq: "GET / HTTP/1.1\r\nHost: 93.184.216.34:22\r\nConnection: close\r\n\r\n"},
			{name: "ExplicitProxyURL", rawReq: "GET http://93.184.216.34:22/ HTTP/1.1\r\nHost: 93.184.216.34:22\r\nConnection: close\r\n\r\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, err := net.Dial("tcp", srv.Listener.Addr().String())
				if err != nil {
					t.Fatalf("Dial: %v", err)
				}
				defer c.Close()
				c.SetDeadline(time.Now().Add(3 * time.Second))
				if _, err := io.WriteString(c, tc.rawReq); err != nil {
					t.Fatalf("Write: %v", err)
				}
				resp, err := http.ReadResponse(bufio.NewReader(c), nil)
				if err != nil {
					t.Fatalf("ReadResponse: %v", err)
				}
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusInternalServerError {
					t.Errorf("status = %d, want 500 (body=%q)", resp.StatusCode, body)
				}
				if !strings.Contains(string(body), errForbiddenPort.Error()) {
					t.Errorf("body = %q, want substring %q", body, errForbiddenPort.Error())
				}
			})
		}
	})
	t.Run("AllowedPortsReachDialer", func(t *testing.T) {
		for _, rawURL := range []string{"http://example.com:80/", "https://example.com:443/"} {
			req, err := http.NewRequest(http.MethodGet, rawURL, nil)
			if err != nil {
				t.Fatalf("NewRequest(%q): %v", rawURL, err)
			}
			_, err = svc.Proxy.Tr.RoundTrip(req)
			if !errors.Is(err, errNonPublicAddr) {
				t.Errorf("RoundTrip(%q) err = %v, want %v", rawURL, err, errNonPublicAddr)
			}
		}
	})
}

func TestOutboundDNS(t *testing.T) {
	t.Run("InternalAndLocalhostBlockedBeforeUpstream", func(t *testing.T) {
		upstream := startFakeDNS(t, fakeDNSOpts{answerIP: [4]byte{10, 0, 0, 1}})
		svc := NewTransparentProxyService(NewTransparentProxyServer(false), nil, DisabledMode, TransparentProxyServiceOpts{
			SkipLogging: true,
			UpstreamDNS: upstream.addr,
		})
		internalCases := []struct {
			name string
			host string
		}{
			{name: "SingleLabelMetadata", host: "metadata"},
			{name: "SingleLabelProxy", host: "proxy"},
			{name: "MetadataGoogleInternal", host: "metadata.google.internal"},
			{name: "MetadataGoogleInternalTrailingDot", host: "metadata.google.internal."},
			{name: "MetadataGoogleInternalUpper", host: "METADATA.GOOGLE.INTERNAL"},
			{name: "MetadataGoog", host: "metadata.goog"},
			{name: "ReverseArpa", host: "1.0.0.127.in-addr.arpa"},
			{name: "DotLocal", host: "host.local"},
			{name: "DotLocaldomain", host: "host.localdomain"},
			{name: "DoubleTrailingDot", host: "metadata.google.internal.."},
			{name: "LocalhostDoubleTrailingDot", host: "localhost.."},
		}
		for _, tc := range internalCases {
			t.Run(tc.name, func(t *testing.T) {
				req, err := http.NewRequest(http.MethodGet, "http://"+tc.host+"/", nil)
				if err != nil {
					t.Fatalf("NewRequest: %v", err)
				}
				_, err = svc.Proxy.Tr.RoundTrip(req)
				var dnsErr *net.DNSError
				if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
					t.Errorf("RoundTrip(%q) err = %v, want *net.DNSError with IsNotFound", tc.host, err)
				}
			})
		}
		localhostCases := []struct {
			name string
			host string
		}{
			{name: "Localhost", host: "localhost"},
			{name: "SubdomainLocalhost", host: "sub.localhost"},
			{name: "LocalhostTrailingDot", host: "localhost."},
		}
		for _, tc := range localhostCases {
			t.Run(tc.name, func(t *testing.T) {
				req, err := http.NewRequest(http.MethodGet, "http://"+tc.host+"/", nil)
				if err != nil {
					t.Fatalf("NewRequest: %v", err)
				}
				_, err = svc.Proxy.Tr.RoundTrip(req)
				if !errors.Is(err, errNonPublicAddr) {
					t.Errorf("RoundTrip(%q) err = %v, want %v", tc.host, err, errNonPublicAddr)
				}
			})
		}
		if got := upstream.queries(); len(got) != 0 {
			t.Errorf("upstream DNS received unexpected queries: %v", got)
		}
	})

	t.Run("ExternalUsesConfiguredUpstreamRooted", func(t *testing.T) {
		upstream := startFakeDNS(t, fakeDNSOpts{answerIP: [4]byte{10, 0, 0, 1}})
		svc := NewTransparentProxyService(NewTransparentProxyServer(false), nil, DisabledMode, TransparentProxyServiceOpts{
			SkipLogging: true,
			UpstreamDNS: upstream.addr,
		})
		for _, host := range []string{"example.com", "EXAMPLE.COM."} {
			req, err := http.NewRequest(http.MethodGet, "http://"+host+"/", nil)
			if err != nil {
				t.Fatalf("NewRequest(%q): %v", host, err)
			}
			_, err = svc.Proxy.Tr.RoundTrip(req)
			if !errors.Is(err, errNonPublicAddr) {
				t.Errorf("RoundTrip(%q) err = %v, want %v", host, err, errNonPublicAddr)
			}
			if err != nil && strings.Contains(err.Error(), "10.0.0.1") {
				t.Errorf("RoundTrip(%q) error leaked resolved IP: %q", host, err.Error())
			}
		}
		got := upstream.queries()
		if len(got) == 0 {
			t.Fatal("upstream DNS received 0 queries, want at least 1")
		}
		for _, q := range got {
			if q != "example.com." {
				t.Errorf("upstream DNS queried %q, want %q", q, "example.com.")
			}
		}
	})

	t.Run("ExternalTCPFallbackOnTruncation", func(t *testing.T) {
		upstream := startFakeDNS(t, fakeDNSOpts{answerIP: [4]byte{10, 0, 0, 1}, truncateUDP: true})
		svc := NewTransparentProxyService(NewTransparentProxyServer(false), nil, DisabledMode, TransparentProxyServiceOpts{
			SkipLogging: true,
			UpstreamDNS: upstream.addr,
		})
		req, err := http.NewRequest(http.MethodGet, "http://example.com/", nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		_, err = svc.Proxy.Tr.RoundTrip(req)
		if !errors.Is(err, errNonPublicAddr) {
			t.Errorf("RoundTrip err = %v, want %v", err, errNonPublicAddr)
		}
		if upstream.tcpHits.Load() == 0 {
			t.Errorf("upstream TCP DNS hits = 0, want > 0 after truncated UDP response")
		}
	})

	t.Run("DefaultServerBlocksInternalWithoutUpstream", func(t *testing.T) {
		srv := NewTransparentProxyServer(false)
		for _, host := range []string{"metadata", "metadata.google.internal", "metadata.google.internal..", "localhost.."} {
			req, err := http.NewRequest(http.MethodGet, "http://"+host+"/", nil)
			if err != nil {
				t.Fatalf("NewRequest(%q): %v", host, err)
			}
			_, err = srv.Tr.RoundTrip(req)
			var dnsErr *net.DNSError
			if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
				t.Errorf("RoundTrip(%q) err = %v, want *net.DNSError with IsNotFound", host, err)
			}
		}
	})
}

// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/elazarl/goproxy"
	"github.com/google/oss-rebuild/internal/cache"
	"github.com/google/oss-rebuild/internal/proxy/handshake"
	"github.com/google/oss-rebuild/pkg/proxy/cert"
	"github.com/google/oss-rebuild/pkg/proxy/netlog"
	"github.com/google/oss-rebuild/pkg/proxy/policy"
)

// TLS port to which proxied TLS traffic should be redirected.
// Used to enable customization during testing.
var tlsPort = "443"

var (
	errNonPublicAddr = errors.New("dialing non-public address is forbidden")
	// RFC 4291 section 2.5.4: global unicast IPv6 addresses are allocated from 2000::/3.
	publicIPv6Prefix = netip.MustParsePrefix("2000::/3")
	// IANA special-purpose prefixes excluded from public internet egress (RFC 6890).
	nonPublicPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),       // RFC 1122 "this network"
		netip.MustParsePrefix("10.0.0.0/8"),      // RFC 1918 private use
		netip.MustParsePrefix("100.64.0.0/10"),   // RFC 6598 shared address space (CGNAT)
		netip.MustParsePrefix("127.0.0.0/8"),     // RFC 1122 loopback
		netip.MustParsePrefix("169.254.0.0/16"),  // RFC 3927 link-local and cloud metadata
		netip.MustParsePrefix("172.16.0.0/12"),   // RFC 1918 private use
		netip.MustParsePrefix("192.0.0.0/24"),    // RFC 6890 IETF protocol assignments
		netip.MustParsePrefix("192.0.2.0/24"),    // RFC 5737 TEST-NET-1
		netip.MustParsePrefix("192.88.99.0/24"),  // RFC 7526 deprecated 6to4 relay anycast
		netip.MustParsePrefix("192.168.0.0/16"),  // RFC 1918 private use
		netip.MustParsePrefix("198.18.0.0/15"),   // RFC 2544 benchmarking
		netip.MustParsePrefix("198.51.100.0/24"), // RFC 5737 TEST-NET-2
		netip.MustParsePrefix("203.0.113.0/24"),  // RFC 5737 TEST-NET-3
		netip.MustParsePrefix("224.0.0.0/4"),     // RFC 5771 multicast
		netip.MustParsePrefix("240.0.0.0/4"),     // RFC 1112 reserved and broadcast
		netip.MustParsePrefix("2001::/23"),       // RFC 2928 IETF protocol assignments and Teredo
		netip.MustParsePrefix("2001:db8::/32"),   // RFC 3849 documentation
		netip.MustParsePrefix("2002::/16"),       // RFC 3056 6to4
		netip.MustParsePrefix("3fff::/20"),       // RFC 9637 documentation
	}
)

// isPublicAddr reports whether a is a globally routable public internet address.
func isPublicAddr(a netip.Addr) bool {
	if !a.IsValid() || a.Zone() != "" {
		return false
	}
	a = a.Unmap()
	if !a.IsGlobalUnicast() {
		return false
	}
	if a.Is6() && !publicIPv6Prefix.Contains(a) {
		return false
	}
	return !slices.ContainsFunc(nonPublicPrefixes, func(p netip.Prefix) bool { return p.Contains(a) })
}

func rejectNonPublicControl(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !isPublicAddr(ap.Addr()) {
		return errNonPublicAddr
	}
	return nil
}

// ConfigureGoproxyCA sets the global intermediate CA used by goproxy.
// NOTE: Call it before a server starts serving. A server keeps the leaves it
// has cached, and they stay signed by the previous CA.
func ConfigureGoproxyCA(ca *tls.Certificate) {
	// TODO: Refactor TLSConfigFromCA to support ed25519.
	goproxy.OkConnect = &goproxy.ConnectAction{Action: goproxy.ConnectAccept, TLSConfig: goproxy.TLSConfigFromCA(ca)}
	goproxy.MitmConnect = &goproxy.ConnectAction{Action: goproxy.ConnectMitm, TLSConfig: goproxy.TLSConfigFromCA(ca)}
	goproxy.HTTPMitmConnect = &goproxy.ConnectAction{Action: goproxy.ConnectHTTPMitm, TLSConfig: goproxy.TLSConfigFromCA(ca)}
	goproxy.RejectConnect = &goproxy.ConnectAction{Action: goproxy.ConnectReject, TLSConfig: goproxy.TLSConfigFromCA(ca)}
}

const (
	// maxCachedCerts bounds certCache because clients choose the hostnames that key it.
	// It sits well above the number of hosts a build is expected to contact.
	maxCachedCerts = 1024
	// RFC 1035 section 2.3.4 limits a domain name to 255 octets.
	maxCachedHostnameLen = 255
)

// certCache is the default goproxy CertStore. Without one, goproxy generates a
// key and signs a leaf certificate for every intercepted connection.
// NOTE: Each server owns one. Leaves are keyed by hostname alone, so a cache
// shared across servers would keep serving leaves signed by a CA that
// ConfigureGoproxyCA replaced.
// NOTE: Entries never expire. goproxy leaves are valid for 365 days and the CA
// from cert.GenerateCA for 7, so the CA runs out first.
type certCache struct {
	certs cache.CoalescingMemoryCache[string, *tls.Certificate]
	mx    sync.Mutex // guards added and ties its reset to Clear
	added int        // hostnames stored in certs since the last Clear
}

// Fetch implements goproxy.CertStorage. Fetches of one hostname share a single
// gen call until the cache is cleared, and a failed gen is not kept.
func (c *certCache) Fetch(hostname string, gen func() (*tls.Certificate, error)) (*tls.Certificate, error) {
	// NOTE: A leaf grows with its hostname, so a name too long to resolve is signed but not kept.
	if len(hostname) > maxCachedHostnameLen {
		return gen()
	}
	// Clearing before GetOrSet rather than inside its fetch function keeps the entry being signed.
	c.mx.Lock()
	if c.added >= maxCachedCerts {
		c.certs.Clear()
		c.added = 0
	}
	c.mx.Unlock()
	return c.certs.GetOrSet(hostname, func() (*tls.Certificate, error) {
		// The cache reports no size, but GetOrSet runs this only for the call that stored an entry.
		// NOTE: Fetches that pass the check above before counting here can exceed the
		// bound by the number in flight, until a later Fetch clears.
		c.mx.Lock()
		c.added++
		c.mx.Unlock()
		return gen()
	})
}

// NewTransparentProxyServer constructs a ProxyHttpServer.
func NewTransparentProxyServer(verbose bool) *goproxy.ProxyHttpServer {
	t := goproxy.NewProxyHttpServer()
	t.Verbose = verbose
	t.CertStore = new(certCache)
	// Ignore pre-existing http(s) proxy env vars.
	t.ConnectDial = nil
	// Timeout and KeepAlive match http.DefaultTransport.
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   rejectNonPublicControl,
	}
	dialContext := func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dialer.DialContext(ctx, network, addr)
		if errors.Is(err, errNonPublicAddr) {
			// Strip net.OpError's resolved IP so goproxy error responses do not disclose internal addresses.
			return nil, errNonPublicAddr
		}
		return c, err
	}
	t.Tr = &http.Transport{
		DialContext: dialContext,
		// Disable default insecure connection by proxy.
		// TODO: This behavior may break clients who need to install and
		// use custom TLS certificates. Roots could be customized on the fly to
		// support this set of use-cases.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: false},
	}

	t.NonproxyHandler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		log.Printf("Nonproxy handler: %s", req.Host)
		if req.Host == "" {
			fmt.Fprintln(w, "proxy: required Host header not populated. HTTP 1.0 request?")
			return
		}
		req.URL.Scheme = "http"
		req.URL.Host = req.Host
		t.ServeHTTP(w, req)
	})
	// NOTE: This could be included in upstream.
	var alwaysMitmHTTP goproxy.FuncHttpsHandler = func(host string, ctx *goproxy.ProxyCtx) (*goproxy.ConnectAction, string) {
		return goproxy.HTTPMitmConnect, host
	}
	t.OnRequest(goproxy.ReqHostMatches(regexp.MustCompile(`^([^:]+|\[[^\]]+\])(:80)?$`))).
		HandleConnect(alwaysMitmHTTP)
	t.OnRequest(goproxy.ReqHostMatches(regexp.MustCompile("^.*:" + tlsPort + "$"))).
		HandleConnect(goproxy.AlwaysMitm)
	t.OnRequest().HandleConnect(goproxy.AlwaysReject)
	return t
}

type PolicyMode string

const (
	DisabledMode    PolicyMode = "disabled"
	EnforcementMode PolicyMode = "enforce"
)

func (m PolicyMode) IsValid() bool {
	switch m {
	case DisabledMode, EnforcementMode:
		return true
	default:
		return false
	}
}

// TransparentProxyService transparently proxies HTTP and HTTPS traffic.
type TransparentProxyService struct {
	Proxy  *goproxy.ProxyHttpServer
	Ca     *tls.Certificate
	Policy *policy.Policy
	Mode   PolicyMode

	mx            *sync.Mutex
	networkLog    *netlog.NetworkActivityLog
	skipLogging   bool
	upstreamDNS   string
	shutdownFuncs []func(context.Context) error
}

// TransparentProxyServiceOpts defines the optional parameters for creating a TransparentProxyService.
type TransparentProxyServiceOpts struct {
	Policy      *policy.Policy
	SkipLogging bool
	UpstreamDNS string
}

// NewTransparentProxyService creates a new TransparentProxyService.
// NOTE: It gives p a CertStore when p has none. That store is keyed by hostname
// alone, so set one beforehand if p signs with more than one CA.
func NewTransparentProxyService(p *goproxy.ProxyHttpServer, ca *tls.Certificate, mode PolicyMode, opts TransparentProxyServiceOpts) TransparentProxyService {
	m := new(sync.Mutex)
	if !mode.IsValid() {
		log.Fatalf("Invalid proxy mode specified: %v", mode)
	}
	if mode != DisabledMode && opts.Policy == nil {
		log.Fatalf("Invalid policy: %v", opts.Policy)
	}
	// NOTE: Callers may pass a goproxy server that NewTransparentProxyServer did not build.
	if p.CertStore == nil {
		p.CertStore = new(certCache)
	}
	networkLog := &netlog.NetworkActivityLog{}
	if !opts.SkipLogging {
		networkLog = netlog.CaptureActivityLog(p, m)
	}
	return TransparentProxyService{
		Proxy:       p,
		Ca:          ca,
		Mode:        mode,
		Policy:      opts.Policy,
		mx:          m,
		networkLog:  networkLog,
		skipLogging: opts.SkipLogging,
		upstreamDNS: opts.UpstreamDNS,
	}
}

// Shutdown attempts to gracefully shutdown all active servers.
func (t *TransparentProxyService) Shutdown(ctx context.Context) error {
	t.mx.Lock()
	funcs := t.shutdownFuncs
	t.shutdownFuncs = nil
	t.mx.Unlock()
	var firstErr error
	for _, shutdown := range funcs {
		if err := shutdown(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ProxyHTTP serves an endpoint that transparently redirects HTTP connections to the proxy server.
// This endpoint also explicitly (i.e. non-transparently) proxies HTTP and TLS connections.
func (t *TransparentProxyService) ProxyHTTP(addr string) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("Error listening for http connections - %v", err)
	}
	server := &http.Server{
		Addr:    addr,
		Handler: t.Proxy,
	}
	t.mx.Lock()
	t.shutdownFuncs = append(t.shutdownFuncs, func(ctx context.Context) error { return server.Shutdown(ctx) })
	t.mx.Unlock()
	if err := server.Serve(ln); err != nil {
		log.Println(err)
	}
}

// ProxyTLS serves an endpoint that transparently redirects TLS connections to the proxy server.
func (t *TransparentProxyService) ProxyTLS(addr string) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("Error listening for https connections - %v", err)
	}
	var inflightRequests sync.WaitGroup
	acceptDone := make(chan struct{})
	defer close(acceptDone)
	t.mx.Lock()
	t.shutdownFuncs = append(t.shutdownFuncs, func(ctx context.Context) error {
		errChan := make(chan error, 1)
		go func() {
			if err := ln.Close(); err != nil {
				errChan <- err
				return
			}
			// NOTE: An Add from a zero count must happen before Wait, so let the
			// accept loop exit first.
			<-acceptDone
			log.Println("Waiting for in-flight requests to complete...")
			inflightRequests.Wait()
			errChan <- nil
		}()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-errChan:
			return err
		}
	})
	t.mx.Unlock()
	for {
		log.Println("Awaiting TLS connection")
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			log.Printf("Error accepting new connection - %v", err)
			continue
		}
		inflightRequests.Go(func() { t.serveTLS(c) })
	}
}

// serveTLS proxies a redirected TLS connection as a CONNECT to its SNI host.
func (t *TransparentProxyService) serveTLS(c net.Conn) {
	log.Println("Connection from ", c.RemoteAddr())
	// Empirical bound: 10s covers ClientHello arrival without pinning idle connections.
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	conn, hello, err := handshake.PeekClientHello(c)
	if err != nil {
		log.Printf("Error accepting new connection - %v", err)
		c.Close()
		return
	}
	c.SetReadDeadline(time.Time{})
	host := hello.ServerName
	if host == "" {
		log.Printf("Cannot support non-SNI enabled clients")
		c.Close()
		return
	}
	log.Printf("Connecting to %s", host)
	connectReq := &http.Request{
		Method: "CONNECT",
		URL: &url.URL{
			Opaque: host,
			Host:   net.JoinHostPort(host, tlsPort),
		},
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Host:       net.JoinHostPort(host, tlsPort),
		Header:     make(http.Header),
		RemoteAddr: c.RemoteAddr().String(),
	}
	resp := eatConnectResponseWriter{conn}
	t.Proxy.ServeHTTP(resp, connectReq)
}

func (t *TransparentProxyService) ServeAdmin(addr string) {
	pemBytes := cert.ToPEM(t.Ca.Leaf)
	jksBytes, err := cert.ToJKS(t.Ca.Leaf)
	if err != nil {
		log.Fatalf("failed to generate Java KeyStore cert: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/cert", func(w http.ResponseWriter, r *http.Request) {
		var b []byte
		switch r.URL.Query().Get("format") {
		case "jks":
			b = jksBytes
		default:
			b = pemBytes
		}
		if _, err := w.Write(b); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	mux.HandleFunc("/summary", func(w http.ResponseWriter, r *http.Request) {
		t.mx.Lock()
		defer t.mx.Unlock()
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		if err := enc.Encode(t.networkLog); err != nil {
			log.Printf("Failed to marshal metadata: %v", err)
			http.Error(w, "Internal Error", http.StatusInternalServerError)
		}
	})
	mux.HandleFunc("/policy", t.policyHandler)
	server := &http.Server{
		Addr:    addr,
		Handler: mux,
	}
	t.mx.Lock()
	t.shutdownFuncs = append(t.shutdownFuncs, func(ctx context.Context) error { return server.Shutdown(ctx) })
	t.mx.Unlock()
	if err := server.ListenAndServe(); err != nil {
		log.Print(err)
	}
}

// policyHandler handles requests to the /policy endpoint.
func (t *TransparentProxyService) policyHandler(w http.ResponseWriter, r *http.Request) {
	t.mx.Lock()
	defer t.mx.Unlock()
	switch r.Method {
	case http.MethodGet:
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		if err := enc.Encode(t.Policy); err != nil {
			log.Printf("Failed to marshal metadata: %v", err)
			http.Error(w, "Internal Error", http.StatusInternalServerError)
		}
	case http.MethodPut:
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "Bad request received. Expected Content-Type: application/json", http.StatusBadRequest)
			return
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "Internal Error", http.StatusInternalServerError)
			return
		}

		var p policy.Policy
		err = json.Unmarshal(body, &p)
		if err != nil {
			http.Error(w, fmt.Sprintf("Error unmarshaling request body: %v", err), http.StatusBadRequest)
			return
		}
		t.Policy = &p
	default:
		log.Printf("Invalid method type received in request: %v", r.Method)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

// Check that the requested url is allowed by the network policy.
func (t *TransparentProxyService) ApplyNetworkPolicy(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Request, *http.Response) {
	if t.Mode == DisabledMode {
		return req, nil
	}
	t.mx.Lock()
	pol := t.Policy
	t.mx.Unlock()
	return pol.Apply(req, ctx)
}

// eatConnectResponseWriter drops the goproxy response to the HTTP CONNECT tunnel creation.
type eatConnectResponseWriter struct {
	net.Conn
}

func (tc eatConnectResponseWriter) Header() http.Header {
	panic("unexpected Header() call")
}

func (tc eatConnectResponseWriter) Write(buf []byte) (int, error) {
	if bytes.Equal(buf, []byte("HTTP/1.1 200 OK\r\n\r\n")) {
		return len(buf), nil // ignore the HTTP OK response Write() from the CONNECT request
	}
	return tc.Conn.Write(buf)
}

func (tc eatConnectResponseWriter) WriteHeader(code int) {
	panic("unexpected WriteHeader() call")
}

func (tc eatConnectResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return tc, bufio.NewReadWriter(bufio.NewReader(tc), bufio.NewWriter(tc)), nil
}

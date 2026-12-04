// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package httpx

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBoundEndpointClientUnix(t *testing.T) {
	dir := must(os.MkdirTemp("/tmp", "bound*"))
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "a%41.sock")

	ln := must(net.Listen("unix", sock))
	defer ln.Close()

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Got-URI", r.RequestURI)
			b, _ := io.ReadAll(r.Body)
			_, _ = w.Write(b)
		}),
	}
	go srv.Serve(ln)
	defer srv.Close()

	t.Chdir(dir)
	for _, endpoint := range []string{"unix://" + filepath.Join(dir, "a%2541.sock"), sock, "a%41.sock"} {
		client := NewBoundEndpointClient(must(NewBoundEndpointTransport(endpoint)))

		resp := must(client.Get("/containers/abc/archive?path=%2Fetc%2Fssl%2Fmy+cert.pem"))
		resp.Body.Close()
		if got := resp.Header.Get("X-Got-URI"); got != "/containers/abc/archive?path=%2Fetc%2Fssl%2Fmy+cert.pem" {
			t.Errorf("X-Got-URI = %q, want %q", got, "/containers/abc/archive?path=%2Fetc%2Fssl%2Fmy+cert.pem")
		}

		headResp := must(client.Head("/_ping"))
		headResp.Body.Close()
		if got := headResp.Header.Get("X-Got-URI"); got != "/_ping" {
			t.Errorf("Head X-Got-URI = %q, want /_ping", got)
		}

		formResp := must(client.PostForm("/submit?x=1", url.Values{"k": {"v"}}))
		body, _ := io.ReadAll(formResp.Body)
		formResp.Body.Close()
		if string(body) != "k=v" || formResp.Header.Get("X-Got-URI") != "/submit?x=1" {
			t.Errorf("PostForm got body=%q uri=%q", body, formResp.Header.Get("X-Got-URI"))
		}

		client.CloseIdleConnections()
	}
}

func TestBoundEndpointClientTCPAndHTTPS(t *testing.T) {
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Method + " " + r.RequestURI))
	}))
	defer httpSrv.Close()

	tcpClient := NewBoundEndpointClient(must(NewBoundEndpointTransport(strings.Replace(httpSrv.URL, "http://", "tcp://", 1))))
	req := must(http.NewRequest(http.MethodGet, "/v1.41/images/gcr.io%2Fproj%2Fimg/json?all=1", nil))
	resp := must(tcpClient.Do(req))
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "GET /v1.41/images/gcr.io%2Fproj%2Fimg/json?all=1" {
		t.Errorf("tcp response = %q", body)
	}
	if req.URL.Host != "" {
		t.Errorf("Do mutated input request Host = %q", req.URL.Host)
	}

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("tls:" + r.RequestURI))
	}))
	defer tlsSrv.Close()

	trHTTPS := must(NewBoundEndpointTransport(tlsSrv.URL + "/prefix"))
	roots := x509.NewCertPool()
	roots.AddCert(tlsSrv.Certificate())
	trHTTPS.TLSClientConfig = &tls.Config{RootCAs: roots}
	tlsResp := must(NewBoundEndpointClient(trHTTPS).Get("/items?limit=5"))
	tlsBody, _ := io.ReadAll(tlsResp.Body)
	tlsResp.Body.Close()
	if string(tlsBody) != "tls:/prefix/items?limit=5" {
		t.Errorf("https response = %q, want tls:/prefix/items?limit=5", tlsBody)
	}

	if _, err := NewBoundEndpointTransport("ftp://example.com"); err == nil {
		t.Error("expected error for unsupported scheme")
	}
}

func TestBoundEndpointClientDoesNotFollowRedirects(t *testing.T) {
	var targetCalled atomic.Bool
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalled.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/other", http.StatusFound)
	}))
	defer redirectSrv.Close()

	client := NewBoundEndpointClient(must(NewBoundEndpointTransport(redirectSrv.URL)))
	resp := must(client.Get("/start"))
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("status = %d, want 302", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); got != targetSrv.URL+"/other" {
		t.Errorf("Location = %q, want %q", got, targetSrv.URL+"/other")
	}
	if targetCalled.Load() {
		t.Error("redirect target should not have been contacted")
	}
}

func TestBoundEndpointValidationAndResolveURL(t *testing.T) {
	for _, bad := range []string{
		"",
		"unix://var/run/docker.sock",
		"unix://",
		"tcp://:2375",
		"http://:8080",
		"http://example.com/api?k=v",
		"https://example.com/api#frag",
		"ftp://example.com",
	} {
		if _, err := NewBoundEndpointTransport(bad); err == nil {
			t.Errorf("NewBoundEndpointTransport(%q) succeeded, want error", bad)
		}
	}

	// IPv6 host without explicit port must not double-bracket the host.
	trIPv6 := must(NewBoundEndpointTransport("tcp://[::1]"))
	if got := trIPv6.ResolveURL(&url.URL{Path: "items"}).RequestURI(); got != "/items" {
		t.Errorf("slashless RequestURI = %q, want /items", got)
	}

	// Base path must not be escaped by ".." and must preserve escaped base segments.
	trBase := must(NewBoundEndpointTransport("https://example.com/a%2Fb"))
	if got := trBase.ResolveURL(&url.URL{Path: "/items"}).RequestURI(); got != "/a%2Fb/items" {
		t.Errorf("escaped base RequestURI = %q, want /a%%2Fb/items", got)
	}
	if got := trBase.ResolveURL(&url.URL{Path: "/../../admin"}).RequestURI(); got != "/a%2Fb/admin" {
		t.Errorf("traversal RequestURI = %q, want /a%%2Fb/admin", got)
	}
	trPlain := must(NewBoundEndpointTransport("https://example.com/prefix"))
	if got := trPlain.ResolveURL(&url.URL{Path: "/../../admin"}).RequestURI(); got != "/prefix/admin" {
		t.Errorf("traversal RequestURI = %q, want /prefix/admin", got)
	}
	if _, err := NewBoundEndpointClient(trPlain).Do(&http.Request{}); err == nil {
		t.Error("Do with nil URL succeeded, want error")
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

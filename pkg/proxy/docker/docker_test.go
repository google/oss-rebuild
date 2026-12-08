// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"archive/tar"
	"bufio"
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/oss-rebuild/internal/httpx"
	"github.com/google/oss-rebuild/internal/proxy/dockerfs"
)

var PEM = []byte(`-----BEGIN CERTIFICATE-----
MIIDczCCAlugAwIBAgICCVowDQYJKoZIhvcNAQELBQAwUDELMAkGA1UEBhMCVVMx
FjAUBgNVBAcTDU5ldyBZb3JrIENpdHkxEzARBgNVBAoTCkdvb2dsZSBMTEMxFDAS
BgNVBAMTC0J1aWxkIFByb3h5MB4XDTIyMDYyOTAyMjk0MFoXDTIyMDcwNjAyMjk0
MFowUDELMAkGA1UEBhMCVVMxFjAUBgNVBAcTDU5ldyBZb3JrIENpdHkxEzARBgNV
BAoTCkdvb2dsZSBMTEMxFDASBgNVBAMTC0J1aWxkIFByb3h5MIIBIjANBgkqhkiG
9w0BAQEFAAOCAQ8AMIIBCgKCAQEArNb/kgcGzysQ2yLj3uTmNjsNn5kR9Vib3In3
I4oc7+MEa9vUe7gYMX0eIeBa+M8ZYpmCs3dct9iV5gdmLvEAjUiDV6RrlcQANJld
yBHovspqbaYgiWBS8tismDFukWXBShXjjIibV4tOhSN1LlstEQ/n+gHuv2brH5Se
yJC/4Dl61n4xHhkrmkO83JAYlPdDRRZsDjHzCH4Nq8FRg3eWZvDwKkJbeI7+VWlk
5hfP64YDItR0uGL7ImebyoQbJxAJVUA/PHMVisDq3mmOMXiVMRx+m1fJaEANRHRw
/v2Cl0Z4JaIpS2FKrCrutLjSFamIjI3xKCDFW4B84nxVNGpjOwIDAQABo1cwVTAO
BgNVHQ8BAf8EBAMCAoQwEwYDVR0lBAwwCgYIKwYBBQUHAwEwDwYDVR0TAQH/BAUw
AwEB/zAdBgNVHQ4EFgQUtm56/qtkbtCh6K84DNVQ3Tkig6EwDQYJKoZIhvcNAQEL
BQADggEBAD+wi1K0TVbgzrSalztcN2ohEkHIB7ywTxXXemnq1s/NZrEi4eyrNVK0
CVejfnhvQBpinDJQD1hYegZtyDt7SnSk5I3m471Z4nSKkjSHcS23v2dQ4yccZ0tx
BAGw9W8A8hGNcpHTjkVK0K5YetDFT3n9WTYnl2U6ALPcoXrG9mZeIagFF06xQuqX
lFM0lw73bbF/W3NYzwe7j7uZqHNwsT8P6TbnhnIsntiRMQptTDX2wyuKBuAV2LSj
bNa8KpdZ2qSaEDCvEWupUk+EtFGar/s+QnySXe8VQXbmNx40Plyucpf8MFkrQShu
pnFfADG87W05vBQr6O/cfLjtpkj1RBQ=
-----END CERTIFICATE-----
`)
var CERT = toCert(PEM)

func toCert(pemCert []byte) x509.Certificate {
	b, _ := pem.Decode(pemCert)
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		panic(err)
	}
	return *c
}

func tempSocketName(t *testing.T) string {
	t.Helper()
	// Explicitly use /tmp over t.TempDir as the former yields a shorter path,
	// which fits better into the small Unix socket name limit (~100 chars).
	f, err := os.CreateTemp("/tmp", "test*.sock")
	if err != nil {
		t.Fatal(err)
	}
	name := f.Name()
	t.Cleanup(func() { os.Remove(name) })
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	return name
}

func asBody(body []byte) io.ReadCloser {
	return io.NopCloser(bytes.NewReader(body))
}

type httpCall struct {
	RequestURI string
	Response   http.Response
}

func fakeHTTPCalls(l net.Listener, calls []httpCall, done chan<- error) {
	m := new(sync.Mutex)
	var i int
	err := http.Serve(l, http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		m.Lock()
		defer m.Unlock()
		defer func() { i++ }()
		if i >= len(calls) {
			done <- fmt.Errorf("Unexpected request: got=%s", req.RequestURI)
			return
		}
		call := calls[i]
		if req.RequestURI != call.RequestURI {
			done <- fmt.Errorf("Unexpected request URI: want=%s got=%s", call.RequestURI, req.RequestURI)
			return
		}
		io.ReadAll(req.Body)
		call.Response.Request = req
		for k, vs := range call.Response.Header {
			for _, v := range vs {
				rw.Header().Add(k, v)
			}
		}
		rw.WriteHeader(call.Response.StatusCode)
		if call.Response.Body == nil {
			call.Response.Body = http.NoBody
		}
		b, _ := io.ReadAll(call.Response.Body)
		if _, err := rw.Write(b); err != nil {
			done <- err
			return
		}
		done <- nil
	}))
	done <- err
}

func orFail(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must1(err error) {
	if err != nil {
		panic(err)
	}
}

func must[T any](v T, err error) T {
	must1(err)
	return v
}

func setupProxy(t *testing.T, sockName string, dtp *ContainerTruststorePatcher) net.Conn {
	t.Helper()
	proxySock := tempSocketName(t)
	ln := must(net.Listen("unix", proxySock))
	srv := &http.Server{Handler: must(dtp.NewProxyServer("unix://" + sockName))}
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close() })
	clientIn := must(net.Dial("unix", proxySock))
	t.Cleanup(func() { _ = clientIn.Close() })
	return clientIn
}

func fileInfo(t *testing.T, name, content, linkTarget string) fs.FileInfo {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if len(linkTarget) > 0 {
		orFail(t, os.Symlink(linkTarget, path))
	} else {
		orFail(t, os.WriteFile(path, []byte(content), fs.ModePerm))
	}
	fi, err := os.Stat(path)
	orFail(t, err)
	return fi
}

func asTar(t *testing.T, name, content, linkTarget string) []byte {
	t.Helper()
	b := new(bytes.Buffer)
	w := tar.NewWriter(b)
	h, err := tar.FileInfoHeader(fileInfo(t, name, content, linkTarget), linkTarget)
	orFail(t, err)
	orFail(t, w.WriteHeader(h))
	_, err = w.Write([]byte(content))
	orFail(t, err)
	w.Close()
	return b.Bytes()
}

func asStatHeader(t *testing.T, name, content, linkTarget string) http.Header {
	t.Helper()
	h := make(http.Header)
	fi := fileInfo(t, name, content, linkTarget)
	j := fmt.Sprintf(`{"name":"%s","size":%d,"mode":420,"mtime":"2022-05-23T12:50:05-04:00","linkTarget":"%s"}`, fi.Name(), fi.Size(), linkTarget)
	buf := new(bytes.Buffer)
	b64e := base64.NewEncoder(base64.URLEncoding, buf)
	_, err := b64e.Write([]byte(j))
	orFail(t, err)
	b64e.Close()
	h.Add("X-Docker-Container-Path-Stat", buf.String())
	return h
}

func statAndOpen(t *testing.T, name, content, linkTarget string) (http.Header, io.ReadCloser) {
	return asStatHeader(t, name, content, linkTarget), asBody(asTar(t, name, content, linkTarget))
}

func TestProxyNormalReq(t *testing.T) {
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{})
	sock := tempSocketName(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	wants := []httpCall{
		{"/_ping", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
	}
	outcome := make(chan error, 1)
	go fakeHTTPCalls(l, wants, outcome)
	// Ping daemon.
	clientIn := setupProxy(t, sock, ctp)
	req, err := http.NewRequest(http.MethodHead, "/_ping", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // HEAD /_ping
	resp, err := http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
}

func TestResolveContainerIDErrors(t *testing.T) {
	closed := httptest.NewServer(nil)
	closed.Close()
	if _, err := resolveContainerID(httpx.NewBoundEndpointClient(must(httpx.NewBoundEndpointTransport(closed.URL))), "abc"); err == nil {
		t.Fatal("expected transport error for closed daemon")
	}

	var status int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	}))
	defer srv.Close()
	client := httpx.NewBoundEndpointClient(must(httpx.NewBoundEndpointTransport(srv.URL)))

	status = http.StatusNotFound
	var notFound containerNotFoundError
	if _, err := resolveContainerID(client, "abc"); !errors.As(err, &notFound) {
		t.Fatalf("404 err = %v, want containerNotFoundError", err)
	}
	status = http.StatusInternalServerError
	if _, err := resolveContainerID(client, "abc"); err == nil {
		t.Fatal("expected error for 500 response")
	}
}

func TestProxyReplacesStaleSocket(t *testing.T) {
	sock := tempSocketName(t)
	// Skipping the unlink on close leaves a stale socket file behind.
	stale, err := net.Listen("unix", sock)
	orFail(t, err)
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	orFail(t, stale.Close())
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{})
	go ctp.Proxy("unix://"+sock, tempSocketName(t))
	for range 100 {
		if fi, err := os.Stat(sock); err == nil && fi.Mode().Perm() == 0660 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("Proxy socket %s never reached mode 0660", sock)
}

func TestProxyTCPDockerHost(t *testing.T) {
	ctp := must(NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{}))
	backendLn := must(net.Listen("tcp", "127.0.0.1:0"))
	defer backendLn.Close()
	backendSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.RequestURI != "/_ping" {
				http.Error(w, "unexpected "+r.RequestURI, http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		}),
	}
	go backendSrv.Serve(backendLn)
	defer backendSrv.Close()

	proxySock := tempSocketName(t)
	go ctp.Proxy("unix://"+proxySock, "tcp://"+backendLn.Addr().String())
	var conn net.Conn
	var err error
	for range 100 {
		conn, err = net.Dial("unix", proxySock)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	must1(err)
	defer conn.Close()

	req := must(http.NewRequest(http.MethodHead, "/_ping", http.NoBody))
	must1(req.Write(conn))
	resp := must(http.ReadResponse(bufio.NewReader(conn), req))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
}

func TestProxyRejectsNonCanonicalPaths(t *testing.T) {
	ctp := must(NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{}))
	var backendCalled atomic.Bool
	backendLn := must(net.Listen("tcp", "127.0.0.1:0"))
	defer backendLn.Close()
	backendSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			backendCalled.Store(true)
			w.WriteHeader(http.StatusOK)
		}),
	}
	go backendSrv.Serve(backendLn)
	defer backendSrv.Close()

	proxySock := tempSocketName(t)
	go ctp.Proxy("unix://"+proxySock, "tcp://"+backendLn.Addr().String())
	var conn net.Conn
	var err error
	for range 100 {
		conn, err = net.Dial("unix", proxySock)
		if err == nil {
			conn.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	must1(err)

	for _, rawPath := range []string{
		"//containers/create",
		"/foo/../containers/create",
		"/containers%2F%2Fcreate",
		"/foo/%2e%2e/containers/create",
	} {
		conn := must(net.Dial("unix", proxySock))
		rawReq := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: docker\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}", rawPath)
		must(io.WriteString(conn, rawReq))
		resp := must(http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost}))
		resp.Body.Close()
		conn.Close()
		if resp.StatusCode != http.StatusTemporaryRedirect {
			t.Errorf("POST %s: status = %d, want 307", rawPath, resp.StatusCode)
		}
		if got := resp.Header.Get("Location"); got != "/containers/create" {
			t.Errorf("POST %s: Location = %q, want /containers/create", rawPath, got)
		}
	}
	if backendCalled.Load() {
		t.Error("backend should not have been contacted for non-canonical paths")
	}
}

func TestPatchOnStart(t *testing.T) {
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{})
	sock := tempSocketName(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	osHeader, osTar := statAndOpen(t, "os-release", "NAME=\"Alpine Linux\"\nID=alpine\nVERSION_ID=3.16.0\n", "")
	certHeader, certTar := statAndOpen(t, "cert.pem", "", "")
	wants := []httpCall{
		// Ping daemon.
		{"/_ping", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Create container.
		{"/containers/create?name=abc", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Start container.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: osHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: osTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Header: certHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: certTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		{"/containers/abc/start", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
	}
	outcome := make(chan error, 1)
	go fakeHTTPCalls(l, wants, outcome)
	// Ping daemon.
	clientIn := setupProxy(t, sock, ctp)
	req, err := http.NewRequest(http.MethodHead, "/_ping", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // HEAD /_ping
	resp, err := http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Create container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/create?name=abc", asBody([]byte(`{"HostConfig": {}}`)))
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // POST /containers/create?name=abc
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Start container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/abc/start", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // GET /containers/abc/json
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/var/cache/proxy.crt
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/var/cache
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/etc/ssl
	orFail(t, <-outcome) // POST /containers/abc/start
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
}

func TestTryPatchOnStartUnknownOS(t *testing.T) {
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{})
	sock := tempSocketName(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	osHeader, osTar := statAndOpen(t, "os-release", "NAME=\"Foo Linux\"\nID=foo\nVERSION_ID=0.0.0\n", "")
	wants := []httpCall{
		// Ping daemon.
		{"/_ping", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Create container.
		{"/containers/create?name=abc", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Start container.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: osHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: osTar}},
		{"/containers/abc/start", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
	}
	outcome := make(chan error, 1)
	go fakeHTTPCalls(l, wants, outcome)
	// Ping daemon.
	clientIn := setupProxy(t, sock, ctp)
	req, err := http.NewRequest(http.MethodHead, "/_ping", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // HEAD /_ping
	resp, err := http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Create container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/create?name=abc", asBody([]byte(`{"HostConfig": {}}`)))
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // POST /containers/create?name=abc
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Start container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/abc/start", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // GET /containers/abc/json
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/var/cache/proxy.crt
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/var/cache
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // POST /containers/abc/start
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
}

func TestUnpatchDuringExport(t *testing.T) {
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{})
	sock := tempSocketName(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	osHeader, osTar := statAndOpen(t, "os-release", "NAME=\"Alpine Linux\"\nID=alpine\nVERSION_ID=3.16.0\n", "")
	certHeader, certTar := statAndOpen(t, "cert.pem", "", "")
	_, newCertTar := statAndOpen(t, "cert.pem", string(PEM), "")
	wants := []httpCall{
		// Ping daemon.
		{"/_ping", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Create container.
		{"/containers/create?name=abc", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Start container.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: osHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: osTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Header: certHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: certTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		{"/containers/abc/start", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Export container.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: newCertTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		{"/containers/abc/export", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
	}
	outcome := make(chan error, len(wants)+1)
	go fakeHTTPCalls(l, wants, outcome)
	// Ping daemon.
	clientIn := setupProxy(t, sock, ctp)
	req, err := http.NewRequest(http.MethodHead, "/_ping", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // HEAD /_ping
	resp, err := http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Create container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/create?name=abc", asBody([]byte(`{"HostConfig": {}}`)))
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // POST /containers/create?name=abc
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Start container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/abc/start", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // GET /containers/abc/json
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/var/cache/proxy.crt
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/var/cache
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/kaniko
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/etc/ssl
	orFail(t, <-outcome) // POST /start
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Export container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodGet, "/containers/abc/export", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // GET /containers/abc/json
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/etc/ssl
	orFail(t, <-outcome) // GET /containers/abc/export
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	io.ReadAll(resp.Body)
	orFail(t, resp.Body.Close())
	// NOTE: Re-patch happens after export request is complete.
	orFail(t, <-outcome) // PUT /archive?path=/etc/ssl
}

func TestCommitStripsConfiguredEnvVars(t *testing.T) {
	ctp := must(NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{
		EnvVars:           []string{"HTTP_PROXY=http://proxy:3128"},
		TruststoreEnvVars: []string{"SSL_CERT_FILE"},
	}))
	gotBody := make(chan []byte, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.RequestURI {
		case "/containers/abc/json":
			_, _ = w.Write([]byte(`{"Id":"def"}`))
		case "/commit?container=abc":
			b, _ := io.ReadAll(r.Body)
			gotBody <- b
			_, _ = w.Write([]byte(`{"Id":"sha256:out"}`))
		default:
			http.Error(w, "unexpected "+r.RequestURI, http.StatusInternalServerError)
		}
	}))
	defer backend.Close()
	proxy := httptest.NewServer(must(ctp.NewProxyServer(backend.URL)))
	defer proxy.Close()

	body := `{"Env":["KEEP=1","HTTP_PROXY=http://proxy:3128","SSL_CERT_FILE=/var/cache/proxy.crt"]}`
	resp := must(proxy.Client().Post(proxy.URL+"/commit?container=abc", "application/json", strings.NewReader(body)))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var cfg struct{ Env []string }
	must1(json.Unmarshal(<-gotBody, &cfg))
	if !slices.Equal(cfg.Env, []string{"KEEP=1"}) {
		t.Fatalf("commit Env = %v, want [KEEP=1]", cfg.Env)
	}
}

func TestUnpatchDuringCommit(t *testing.T) {
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{})
	sock := tempSocketName(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	osHeader, osTar := statAndOpen(t, "os-release", "NAME=\"Alpine Linux\"\nID=alpine\nVERSION_ID=3.16.0\n", "")
	certHeader, certTar := statAndOpen(t, "cert.pem", "", "")
	_, newCertTar := statAndOpen(t, "cert.pem", string(PEM), "")
	wants := []httpCall{
		// Ping daemon.
		{"/_ping", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Create container.
		{"/containers/create?name=abc", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Start container.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: osHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: osTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Header: certHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: certTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		{"/containers/abc/start", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Commit container.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: newCertTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		{"/commit?container=abc", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "sha256:foo"}`))}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
	}
	outcome := make(chan error, len(wants)+1)
	go fakeHTTPCalls(l, wants, outcome)
	// Ping daemon.
	clientIn := setupProxy(t, sock, ctp)
	req, err := http.NewRequest(http.MethodHead, "/_ping", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // HEAD /_ping
	resp, err := http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Create container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/create?name=abc", asBody([]byte(`{"HostConfig": {}}`)))
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // POST /containers/create?name=abc
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Start container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/abc/start", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // GET /containers/abc/json
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/var/cache/proxy.crt
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/var/cache
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/kaniko
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/etc/ssl
	orFail(t, <-outcome) // POST /start
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Commit container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/commit?container=abc", asBody([]byte(`null`)))
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // GET /containers/abc/json
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/etc/ssl
	orFail(t, <-outcome) // GET /containers/abc/export
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	io.ReadAll(resp.Body)
	orFail(t, resp.Body.Close())
	// NOTE: Re-patch happens after export request is complete.
	orFail(t, <-outcome) // PUT /archive?path=/etc/ssl
}

func TestUnpatchDuringCommitWithEnvVars(t *testing.T) {
	ctp := must(NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{
		EnvVars:           []string{"HTTP_PROXY=http://proxy:3128"},
		TruststoreEnvVars: []string{"SSL_CERT_FILE"},
	}))
	l := must(net.Listen("tcp", "127.0.0.1:0"))
	defer l.Close()
	osHeader, osTar := statAndOpen(t, "os-release", "NAME=\"Alpine Linux\"\nID=alpine\nVERSION_ID=3.16.0\n", "")
	certHeader, certTar := statAndOpen(t, "cert.pem", "", "")
	_, newCertTar := statAndOpen(t, "cert.pem", string(PEM), "")
	wants := []httpCall{
		// Start container.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: osHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: osTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Header: certHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: certTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK}},
		{"/containers/abc/start", http.Response{StatusCode: http.StatusOK}},
		// Commit container: revert truststore before temp commit, clean up temp resources, then repatch.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: newCertTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def", "Config": {"Env": ["USER_VAR=1", "HTTP_PROXY=http://proxy:3128", "SSL_CERT_FILE=/var/cache/proxy.crt"]}}`))}},
		{"/commit?container=def", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "sha256:tempimg"}`))}},
		{"/containers/create", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "tempcnt"}`))}},
		{"/commit?container=tempcnt", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "sha256:final"}`))}},
		{"/containers/tempcnt", http.Response{StatusCode: http.StatusNoContent}},
		{"/images/sha256:tempimg", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK}},
	}
	outcome := make(chan error, len(wants)+1)
	go fakeHTTPCalls(l, wants, outcome)
	proxy := httptest.NewServer(must(ctp.NewProxyServer("http://" + l.Addr().String())))
	defer proxy.Close()

	for _, path := range []string{"/containers/abc/start", "/commit?container=abc"} {
		resp := must(proxy.Client().Post(proxy.URL+path, "", http.NoBody))
		_, _ = io.ReadAll(resp.Body)
		must1(resp.Body.Close())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", path, resp.StatusCode)
		}
	}
	for range wants {
		must1(<-outcome)
	}
}

func TestPatchOnStartWithJavaEnv(t *testing.T) {
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{JavaTruststoreEnvVar: true})
	sock := tempSocketName(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	osHeader, osTar := statAndOpen(t, "os-release", "NAME=\"Alpine Linux\"\nID=alpine\nVERSION_ID=3.16.0\n", "")
	certHeader, certTar := statAndOpen(t, "cert.pem", "", "")
	wants := []httpCall{
		// Ping daemon.
		{"/_ping", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Create container.
		{"/containers/create?name=abc", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Start container.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt.jks", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: osHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: osTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Header: certHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: certTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		{"/containers/abc/start", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
	}
	outcome := make(chan error, 1)
	go fakeHTTPCalls(l, wants, outcome)
	// Ping daemon.
	clientIn := setupProxy(t, sock, ctp)
	req, err := http.NewRequest(http.MethodHead, "/_ping", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // HEAD /_ping
	resp, err := http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Create container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/create?name=abc", asBody([]byte(`{"HostConfig": {}}`)))
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // POST /containers/create?name=abc
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Start container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/abc/start", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // GET /containers/abc/json
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/var/cache/proxy.crt
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/var/cache
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/var/cache/proxy.crt.jks
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/var/cache
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/etc/ssl
	orFail(t, <-outcome) // POST /containers/abc/start
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
}

func TestPatchOnStartWithProxySocket(t *testing.T) {
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{RecursiveProxy: true})
	sock := tempSocketName(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	osHeader, osTar := statAndOpen(t, "os-release", "NAME=\"Alpine Linux\"\nID=alpine\nVERSION_ID=3.16.0\n", "")
	certHeader, certTar := statAndOpen(t, "cert.pem", "", "")
	wants := []httpCall{
		// Ping daemon.
		{"/_ping", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Create container.
		{"/containers/create?name=abc", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Start container.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: osHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: osTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Header: certHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: certTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		{"/containers/abc/start", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
	}
	outcome := make(chan error, 1)
	go fakeHTTPCalls(l, wants, outcome)
	// Ping daemon.
	clientIn := setupProxy(t, sock, ctp)
	req, err := http.NewRequest(http.MethodHead, "/_ping", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // HEAD /_ping
	resp, err := http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Create container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/create?name=abc", asBody([]byte(`{"HostConfig": {}}`)))
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // POST /containers/create?name=abc
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Start container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/abc/start", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // GET /containers/abc/json
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/var/cache/proxy.crt
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/var/cache
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/etc/ssl
	orFail(t, <-outcome) // POST /containers/abc/start
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
}

func TestPatchOnStartWithExistingBazelRC(t *testing.T) {
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{JavaTruststoreEnvVar: true, BazelTruststore: true})
	sock := tempSocketName(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	osHeader, osTar := statAndOpen(t, "os-release", "NAME=\"Alpine Linux\"\nID=alpine\nVERSION_ID=3.16.0\n", "")
	certHeader, certTar := statAndOpen(t, "cert.pem", "", "")
	bazelRCHeader, bazelRCTar := statAndOpen(t, "bazel.bazelrc", "", "")
	wants := []httpCall{
		// Ping daemon.
		{"/_ping", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Create container.
		{"/containers/create?name=abc", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Start container.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt.jks", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fetc%2Fbazel.bazelrc", http.Response{StatusCode: http.StatusOK, Header: bazelRCHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fbazel.bazelrc", http.Response{StatusCode: http.StatusOK, Body: bazelRCTar}},
		{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: osHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: osTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Header: certHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: certTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		{"/containers/abc/start", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
	}
	outcome := make(chan error, 1)
	go fakeHTTPCalls(l, wants, outcome)
	// Ping daemon.
	clientIn := setupProxy(t, sock, ctp)
	req, err := http.NewRequest(http.MethodHead, "/_ping", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // HEAD /_ping
	resp, err := http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Create container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/create?name=abc", asBody([]byte(`{"HostConfig": {}}`)))
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // POST /containers/create?name=abc
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Start container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/abc/start", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // GET /containers/abc/json
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/var/cache/proxy.crt
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/var/cache
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/var/cache/proxy.crt.jks
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/var/cache
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/bazel.bazelrc
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/bazel.bazelrc
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/etc
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/etc/ssl
	orFail(t, <-outcome) // POST /containers/abc/start
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
}

func TestPatchOnStartWithNewBazelRC(t *testing.T) {
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{JavaTruststoreEnvVar: true, BazelTruststore: true})
	sock := tempSocketName(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	osHeader, osTar := statAndOpen(t, "os-release", "NAME=\"Alpine Linux\"\nID=alpine\nVERSION_ID=3.16.0\n", "")
	certHeader, certTar := statAndOpen(t, "cert.pem", "", "")
	wants := []httpCall{
		// Ping daemon.
		{"/_ping", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Create container.
		{"/containers/create?name=abc", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Start container.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt.jks", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fetc%2Fbazel.bazelrc", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc%2Fbazel.bazelrc", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: osHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: osTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Header: certHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: certTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		{"/containers/abc/start", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
	}
	outcome := make(chan error, 1)
	go fakeHTTPCalls(l, wants, outcome)
	// Ping daemon.
	clientIn := setupProxy(t, sock, ctp)
	req, err := http.NewRequest(http.MethodHead, "/_ping", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // HEAD /_ping
	resp, err := http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Create container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/create?name=abc", asBody([]byte(`{"HostConfig": {}}`)))
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // POST /containers/create?name=abc
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Start container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/abc/start", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // GET /containers/abc/json
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/var/cache/proxy.crt
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/var/cache
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/var/cache/proxy.crt.jks
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/var/cache
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/bazel.bazelrc
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/bazel.bazelrc
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/etc
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/etc/ssl
	orFail(t, <-outcome) // POST /containers/abc/start
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
}
func TestPatchOnStartWithCustomFiles(t *testing.T) {
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{
		CustomFiles: map[string]CustomFile{
			"/etc/custom.conf": {
				Content: []byte("my content"),
				Mode:    OverwriteExisting,
			},
		},
	})
	sock := tempSocketName(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	osHeader, osTar := statAndOpen(t, "os-release", "NAME=\"Alpine Linux\"\nID=alpine\nVERSION_ID=3.16.0\n", "")
	certHeader, certTar := statAndOpen(t, "cert.pem", "", "")
	wants := []httpCall{
		// Ping daemon.
		{"/_ping", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Create container.
		{"/containers/create?name=abc", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Start container.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: osHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: osTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Header: certHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: certTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		{"/containers/abc/start", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
	}
	outcome := make(chan error, 1)
	go fakeHTTPCalls(l, wants, outcome)
	// Ping daemon.
	clientIn := setupProxy(t, sock, ctp)
	req, err := http.NewRequest(http.MethodHead, "/_ping", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // HEAD /_ping
	resp, err := http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Create container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/create?name=abc", asBody([]byte(`{"HostConfig": {}}`)))
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // POST /containers/create?name=abc
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	// Start container.
	clientIn = setupProxy(t, sock, ctp)
	req, err = http.NewRequest(http.MethodPost, "/containers/abc/start", http.NoBody)
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	orFail(t, <-outcome) // GET /containers/abc/json
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/var/cache/proxy.crt
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/var/cache
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/custom.conf
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/custom.conf
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/etc
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/kaniko
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/os-release
	orFail(t, <-outcome) // HEAD /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // GET /containers/def/archive?path=/etc/ssl/cert.pem
	orFail(t, <-outcome) // PUT /containers/def/archive?path=/etc/ssl
	orFail(t, <-outcome) // POST /containers/abc/start
	resp, err = http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
}

func TestNetworkOverrideOnCreate(t *testing.T) {
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{NetworkOverride: "container:build"})
	sock := tempSocketName(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	bodies := make(chan []byte, 1)
	go http.Serve(l, http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		bodies <- b
	}))
	// Docker 29 clients omit NetworkMode and populate EndpointsConfig.
	clientIn := setupProxy(t, sock, ctp)
	req, err := http.NewRequest(http.MethodPost, "/containers/create?name=abc", asBody([]byte(`{"NetworkingConfig":{"EndpointsConfig":{"default":{}}}}`)))
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	got := <-bodies
	resp, err := http.ReadResponse(bufio.NewReader(clientIn), req)
	orFail(t, err)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusOK, resp.StatusCode)
	}
	var spec struct {
		HostConfig       struct{ NetworkMode string }
		NetworkingConfig map[string]any
	}
	orFail(t, json.Unmarshal(got, &spec))
	if spec.HostConfig.NetworkMode != "container:build" {
		t.Errorf("Unexpected NetworkMode: want=container:build got=%s", spec.HostConfig.NetworkMode)
	}
	if _, ok := spec.NetworkingConfig["EndpointsConfig"]; ok {
		t.Errorf("Unexpected EndpointsConfig in forwarded spec: %s", got)
	}
}

func TestProxyUpgradedConnection(t *testing.T) {
	for _, tc := range []struct {
		name         string
		path         string
		upgrade      string
		reqBody      string
		serverBanner string
		pipelined    string
		more         string
	}{
		{
			name:         "h2c",
			path:         "/grpc",
			upgrade:      "h2c",
			serverBanner: "server-hello",
			pipelined:    "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n",
			more:         "more-frames",
		},
		{
			name:         "tcp_with_body",
			path:         "/v1.55/exec/123/start",
			upgrade:      "tcp",
			reqBody:      `{"Detach":false,"Tty":false}`,
			serverBanner: "exec-stdout",
			pipelined:    "pipelined-stdin-",
			more:         "more-stdin",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctp := must(NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{}))
			sock := tempSocketName(t)
			l := must(net.Listen("unix", sock))
			defer l.Close()

			serverGotBody := make(chan string, 1)
			serverGotStream := make(chan string, 1)
			go func() {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				br := bufio.NewReader(conn)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				body, _ := io.ReadAll(req.Body)
				serverGotBody <- string(body)
				if req.Header.Get("Upgrade") != tc.upgrade {
					return
				}
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: %s\r\n\r\n%s", tc.upgrade, tc.serverBanner)
				rest, _ := io.ReadAll(br)
				serverGotStream <- string(rest)
			}()

			clientIn := setupProxy(t, sock, ctp)
			// Pipeline post-upgrade bytes with the request so the proxy's buffered reader holds them.
			rawReq := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: docker\r\nConnection: Upgrade\r\nUpgrade: %s\r\nContent-Length: %d\r\n\r\n%s%s", tc.path, tc.upgrade, len(tc.reqBody), tc.reqBody, tc.pipelined)
			must(io.WriteString(clientIn, rawReq))

			clientBuf := bufio.NewReader(clientIn)
			resp := must(http.ReadResponse(clientBuf, &http.Request{Method: http.MethodPost}))
			if resp.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusSwitchingProtocols)
			}
			gotServer := make([]byte, len(tc.serverBanner))
			must(io.ReadFull(clientBuf, gotServer))
			if string(gotServer) != tc.serverBanner {
				t.Fatalf("server stream = %q, want %q", gotServer, tc.serverBanner)
			}

			must(io.WriteString(clientIn, tc.more))
			must1(clientIn.Close())

			if got := <-serverGotBody; got != tc.reqBody {
				t.Fatalf("upgrade request body = %q, want %q", got, tc.reqBody)
			}
			if got, want := <-serverGotStream, tc.pipelined+tc.more; got != want {
				t.Fatalf("client stream = %q, want %q", got, want)
			}
		})
	}
}

func TestRestartPatchedContainer(t *testing.T) {
	ctp := must(NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{}))
	ps := ctp.leasePatchSet("def")
	ps.Patches = []patch{{}}
	ps.Unlock()

	var mu sync.Mutex
	var paths []string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.RequestURI)
		mu.Unlock()
		if r.RequestURI == "/containers/abc/json" {
			_, _ = w.Write([]byte(`{"Id":"def"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()
	proxy := httptest.NewServer(must(ctp.NewProxyServer(backend.URL)))
	defer proxy.Close()

	resp := must(proxy.Client().Post(proxy.URL+"/containers/abc/restart", "", http.NoBody))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	want := []string{"/containers/abc/json", "/containers/abc/restart"}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(paths, want) {
		t.Fatalf("backend calls = %v, want %v", paths, want)
	}
}

func TestUnpatchCustomFilesAndBazelRCDuringExport(t *testing.T) {
	ctp := must(NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{
		BazelTruststore: true,
		CustomFiles: map[string]CustomFile{
			"/etc/custom.conf": {Content: []byte("extra"), Mode: AppendToExisting},
		},
	}))
	l := must(net.Listen("tcp", "127.0.0.1:0"))
	defer l.Close()
	osHeader, osTar := statAndOpen(t, "os-release", "NAME=\"Alpine Linux\"\nID=alpine\nVERSION_ID=3.16.0\n", "")
	certHeader, certTar := statAndOpen(t, "cert.pem", "", "")
	_, newCertTar := statAndOpen(t, "cert.pem", string(PEM), "")
	bazelRCHeader, bazelRCTar := statAndOpen(t, "bazel.bazelrc", "", "")
	_, newBazelRCTar := statAndOpen(t, "bazel.bazelrc", "startup --host_jvm_args=-Djavax.net.ssl.trustStore="+ProxyCertJKSPath, "")
	customHeader, customTar := statAndOpen(t, "custom.conf", "orig\n", "")
	_, newCustomTar := statAndOpen(t, "custom.conf", "orig\nextra", "")
	wants := []httpCall{
		// Start container.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fetc%2Fbazel.bazelrc", http.Response{StatusCode: http.StatusOK, Header: bazelRCHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fbazel.bazelrc", http.Response{StatusCode: http.StatusOK, Body: bazelRCTar}},
		{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusOK, Header: customHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusOK, Body: customTar}},
		{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: osHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: osTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Header: certHeader}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: certTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK}},
		{"/containers/abc/start", http.Response{StatusCode: http.StatusOK}},
		// Export container: reverts bazelrc, custom.conf, and cert.pem, exports, and re-applies all 3.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
		{"/containers/def/archive?path=%2Fetc%2Fbazel.bazelrc", http.Response{StatusCode: http.StatusOK, Body: newBazelRCTar}},
		{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusOK, Body: newCustomTar}},
		{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusOK, Body: newCertTar}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK}},
		{"/containers/abc/export", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
		{"/containers/def/archive?path=%2Fetc%2Fssl", http.Response{StatusCode: http.StatusOK}},
	}
	outcome := make(chan error, len(wants)+1)
	go fakeHTTPCalls(l, wants, outcome)
	proxy := httptest.NewServer(must(ctp.NewProxyServer("http://" + l.Addr().String())))
	defer proxy.Close()

	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/containers/abc/start"},
		{http.MethodGet, "/containers/abc/export"},
	} {
		resp := must(proxy.Client().Do(must(http.NewRequest(tc.method, proxy.URL+tc.path, http.NoBody))))
		_, _ = io.ReadAll(resp.Body)
		must1(resp.Body.Close())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: status = %d, want 200", tc.method, tc.path, resp.StatusCode)
		}
	}
	for range wants {
		must1(<-outcome)
	}
}

func TestTruststoreSkipAndRollback(t *testing.T) {
	for _, tc := range []struct {
		name  string
		wants func(t *testing.T) []httpCall
	}{
		{
			name: "MissingTruststore",
			wants: func(t *testing.T) []httpCall {
				customHeader, customTar := statAndOpen(t, "custom.conf", "orig\n", "")
				_, newCustomTar := statAndOpen(t, "custom.conf", "orig\nextra", "")
				debianHeader, debianTar := statAndOpen(t, "os-release", "ID=debian\n", "")
				return []httpCall{
					// Start: applies custom.conf, skips missing truststore without rolling back.
					{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
					{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
					{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
					{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusOK, Header: customHeader}},
					{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusOK, Body: customTar}},
					{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
					{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
					{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: debianHeader}},
					{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: debianTar}},
					{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcerts%2Fca-certificates.crt", http.Response{StatusCode: http.StatusNotFound}},
					{"/containers/abc/start", http.Response{StatusCode: http.StatusOK}},
					// Export: custom.conf stayed tracked, so it is reverted and re-applied.
					{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
					{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusOK, Body: newCustomTar}},
					{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
					{"/containers/abc/export", http.Response{StatusCode: http.StatusOK}},
					{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
				}
			},
		},
		{
			name: "UnsupportedDistro",
			wants: func(t *testing.T) []httpCall {
				customHeader, customTar := statAndOpen(t, "custom.conf", "orig\n", "")
				_, newCustomTar := statAndOpen(t, "custom.conf", "orig\nextra", "")
				unknownHeader, unknownTar := statAndOpen(t, "os-release", "ID=nixos\n", "")
				return []httpCall{
					// Start: applies custom.conf, skips unsupported distro without rolling back.
					{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
					{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
					{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
					{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusOK, Header: customHeader}},
					{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusOK, Body: customTar}},
					{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
					{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
					{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: unknownHeader}},
					{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: unknownTar}},
					{"/containers/abc/start", http.Response{StatusCode: http.StatusOK}},
					// Export: custom.conf stayed tracked, so it is reverted and re-applied.
					{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
					{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusOK, Body: newCustomTar}},
					{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
					{"/containers/abc/export", http.Response{StatusCode: http.StatusOK}},
					{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
				}
			},
		},
		{
			name: "TruststoreError",
			wants: func(t *testing.T) []httpCall {
				customHeader, customTar := statAndOpen(t, "custom.conf", "orig\n", "")
				_, newCustomTar := statAndOpen(t, "custom.conf", "orig\nextra", "")
				alpineHeader, alpineTar := statAndOpen(t, "os-release", "ID=alpine\n", "")
				return []httpCall{
					// Start: truststore read returns 500, triggering rollback of custom.conf.
					{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
					{"/containers/def/archive?path=%2Fvar%2Fcache%2Fproxy.crt", http.Response{StatusCode: http.StatusNotFound}},
					{"/containers/def/archive?path=%2Fvar%2Fcache", http.Response{StatusCode: http.StatusOK}},
					{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusOK, Header: customHeader}},
					{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusOK, Body: customTar}},
					{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
					{"/containers/def/archive?path=%2Fkaniko", http.Response{StatusCode: http.StatusNotFound}},
					{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Header: alpineHeader}},
					{"/containers/def/archive?path=%2Fetc%2Fos-release", http.Response{StatusCode: http.StatusOK, Body: alpineTar}},
					{"/containers/def/archive?path=%2Fetc%2Fssl%2Fcert.pem", http.Response{StatusCode: http.StatusInternalServerError}},
					// Rollback reverts custom.conf and clears patchset.
					{"/containers/def/archive?path=%2Fetc%2Fcustom.conf", http.Response{StatusCode: http.StatusOK, Body: newCustomTar}},
					{"/containers/def/archive?path=%2Fetc", http.Response{StatusCode: http.StatusOK}},
					{"/containers/abc/start", http.Response{StatusCode: http.StatusOK}},
					// Export: patchset is empty, so no archive calls happen.
					{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def"}`))}},
					{"/containers/abc/export", http.Response{StatusCode: http.StatusOK}},
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wants := tc.wants(t)
			ctp := must(NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{
				CustomFiles: map[string]CustomFile{
					"/etc/custom.conf": {Content: []byte("extra"), Mode: AppendToExisting},
				},
			}))
			l := must(net.Listen("tcp", "127.0.0.1:0"))
			defer l.Close()
			outcome := make(chan error, len(wants)+1)
			go fakeHTTPCalls(l, wants, outcome)
			proxy := httptest.NewServer(must(ctp.NewProxyServer("http://" + l.Addr().String())))
			defer proxy.Close()

			for _, req := range []struct{ method, path string }{
				{http.MethodPost, "/containers/abc/start"},
				{http.MethodGet, "/containers/abc/export"},
			} {
				resp := must(proxy.Client().Do(must(http.NewRequest(req.method, proxy.URL+req.path, http.NoBody))))
				_, _ = io.ReadAll(resp.Body)
				must1(resp.Body.Close())
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("%s %s: status = %d, want 200", req.method, req.path, resp.StatusCode)
				}
			}
			for range wants {
				must1(<-outcome)
			}
		})
	}
}

func TestPatchExecEnvVars(t *testing.T) {
	ctp := must(NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{
		EnvVars:              []string{"CUSTOM_KEY=custom_val"},
		TruststoreEnvVars:    []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE"},
		JavaTruststoreEnvVar: true,
		RecursiveProxy:       true,
	}))
	gotBody := make(chan []byte, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != "/v1.41/containers/abc/exec" {
			http.Error(w, "unexpected "+r.RequestURI, http.StatusNotFound)
			return
		}
		b, _ := io.ReadAll(r.Body)
		gotBody <- b
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"Id":"exec123"}`))
	}))
	defer backend.Close()
	proxy := httptest.NewServer(must(ctp.NewProxyServer(backend.URL)))
	defer proxy.Close()

	body := `{"AttachStdout":true,"Cmd":["sh","-c","env"],"Env":["JAVA_TOOL_OPTIONS=-Xmx1g"]}`
	resp := must(proxy.Client().Post(proxy.URL+"/v1.41/containers/abc/exec", "application/json", strings.NewReader(body)))
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d, want 201", resp.StatusCode)
	}
	patched := <-gotBody
	for _, want := range []string{
		"CUSTOM_KEY=custom_val",
		"SSL_CERT_FILE=" + ProxyCertPath,
		"CURL_CA_BUNDLE=" + ProxyCertPath,
		"JAVA_TOOL_OPTIONS=-Xmx1g -Djavax.net.ssl.trustStore=" + ProxyCertJKSPath,
		"DOCKER_HOST=unix://" + proxySocketPath,
	} {
		if !bytes.Contains(patched, []byte(want)) {
			t.Errorf("patched exec body missing %q: %s", want, patched)
		}
	}
}

func TestDockerRouting(t *testing.T) {
	ctp := must(NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{
		EnvVars: []string{"PROXY_TEST=1"},
	}))

	var mu sync.Mutex
	var resolved []string
	backendSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/containers/create") {
			if body, _ := io.ReadAll(r.Body); bytes.Contains(body, []byte("PROXY_TEST=1")) {
				resolved = append(resolved, "create-patched")
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if rest, ok := strings.CutPrefix(r.URL.Path, "/prefix/containers/"); ok {
			if id, ok := strings.CutSuffix(rest, "/json"); ok && !strings.Contains(id, "/") {
				resolved = append(resolved, id)
				_, _ = w.Write([]byte(`{"Id":"resolved-` + id + `"}`))
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer backendSrv.Close()

	// Exercise routing with an upstream base-path prefix too.
	proxySrv := httptest.NewServer(must(ctp.NewProxyServer(backendSrv.URL + "/prefix")))
	defer proxySrv.Close()

	for _, tc := range []struct {
		method      string
		path        string
		body        string
		wantStatus  int
		wantResolve string
	}{
		{http.MethodPost, "/containers/abc/start", "", http.StatusOK, "abc"},
		{http.MethodPost, "/v1.41/containers/my-cnt/start", "", http.StatusOK, "my-cnt"},
		{http.MethodPost, "/v1.43./containers/my-cnt/start", "", http.StatusOK, "my-cnt"},
		{http.MethodPost, "/containers%2Fmy-cnt%2Fstart", "", http.StatusOK, "my-cnt"},
		{http.MethodPost, "/containers%2Fcreate", `{"HostConfig":{}}`, http.StatusOK, "create-patched"},
		{http.MethodPost, "/v1.43./containers/create", `{"HostConfig":{}}`, http.StatusOK, "create-patched"},
		{http.MethodGet, "/v1.41/containers/my-cnt/start", "", http.StatusOK, ""},
		{http.MethodPost, "/containers//start", "", http.StatusTemporaryRedirect, ""},
		{http.MethodPost, "/containers/abc/start/extra", "", http.StatusOK, ""},
		{http.MethodPost, "/commit?container=c1", "{}", http.StatusOK, "c1"},
		{http.MethodPost, "/v1.55/commit?container=c2", "{}", http.StatusOK, "c2"},
		// /volumes/commit must not treat /volumes as an API version prefix.
		{http.MethodPost, "/volumes/commit?container=c3", "{}", http.StatusOK, ""},
	} {
		mu.Lock()
		resolved = nil
		mu.Unlock()

		// Use a raw TCP connection so http.Client does not clean "/containers//start".
		conn := must(net.Dial("tcp", proxySrv.Listener.Addr().String()))
		rawReq := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: docker\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", tc.method, tc.path, len(tc.body), tc.body)
		must(io.WriteString(conn, rawReq))
		resp := must(http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: tc.method}))
		resp.Body.Close()
		conn.Close()
		if resp.StatusCode != tc.wantStatus {
			t.Errorf("%s %s: status = %d, want %d", tc.method, tc.path, resp.StatusCode, tc.wantStatus)
		}

		mu.Lock()
		gotResolved := slices.Clone(resolved)
		mu.Unlock()
		var wantResolved []string
		if tc.wantResolve != "" {
			wantResolved = []string{tc.wantResolve}
		}
		if !slices.Equal(gotResolved, wantResolved) {
			t.Errorf("%s %s: resolved = %v, want %v", tc.method, tc.path, gotResolved, wantResolved)
		}
	}
}

func TestChunkedHeaderFlushedBeforeBody(t *testing.T) {
	ctp := must(NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{}))

	unblockExit := make(chan struct{})
	backendSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Transfer-Encoding", "chunked")
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		<-unblockExit
		_, _ = w.Write([]byte(`{"StatusCode":0}`))
	}))
	defer backendSrv.Close()

	proxySrv := httptest.NewServer(must(ctp.NewProxyServer(backendSrv.URL)))
	defer proxySrv.Close()

	resp := must(proxySrv.Client().Post(proxySrv.URL+"/v1.56/containers/abc/wait?condition=next-exit", "", http.NoBody))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("wait status = %d, want 200", resp.StatusCode)
	}
	close(unblockExit)
	body := must(io.ReadAll(resp.Body))
	if string(body) != `{"StatusCode":0}` {
		t.Fatalf("wait body = %q, want %q", body, `{"StatusCode":0}`)
	}
}

func TestRejectProxyFormAndConnectRequests(t *testing.T) {
	ctp := must(NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{}))

	var backendCalled atomic.Bool
	backendSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backendCalled.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer backendSrv.Close()

	proxySrv := httptest.NewServer(must(ctp.NewProxyServer(backendSrv.URL)))
	defer proxySrv.Close()

	proxyAddr := proxySrv.Listener.Addr().String()
	backendAddr := backendSrv.Listener.Addr().String()

	conn := must(net.Dial("tcp", proxyAddr))
	defer conn.Close()
	must(fmt.Fprintf(conn, "GET %s/v1.41/containers/abc/export HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", backendSrv.URL, backendAddr))
	resp := must(http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodGet}))
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("proxy-form status = %d, want 400", resp.StatusCode)
	}

	conn2 := must(net.Dial("tcp", proxyAddr))
	defer conn2.Close()
	must(fmt.Fprintf(conn2, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", backendAddr, backendAddr))
	if _, err := http.ReadResponse(bufio.NewReader(conn2), &http.Request{Method: http.MethodConnect}); err == nil {
		t.Fatal("expected CONNECT request to be rejected")
	}
	if backendCalled.Load() {
		t.Fatal("backend should not have been contacted")
	}
}

func TestDeferredEOFWriter(t *testing.T) {
	largeBody := bytes.Repeat([]byte("0123456789abcdef"), 2048) // 32 KiB, exceeds net/http's 2 KiB buffer
	for _, tc := range []struct {
		name              string
		status            int
		body              []byte
		chunked           bool
		wantContentLength int64
	}{
		{name: "Empty", status: http.StatusOK, wantContentLength: 0},
		{name: "SmallFixedLength", status: http.StatusOK, body: []byte("export-stream"), wantContentLength: 13},
		{name: "LargeFixedLength", status: http.StatusOK, body: largeBody, wantContentLength: -1},
		{name: "NoContent204", status: http.StatusNoContent, wantContentLength: 0},
		{name: "ChunkedStreaming", status: http.StatusOK, body: []byte("chunk-one-chunk-two"), chunked: true, wantContentLength: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cleanupEntered, releaseCleanup, releaseBody := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var cleanupDone atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() { close(cleanupEntered); <-releaseCleanup; cleanupDone.Store(true) }()
				dw := &deferredEOFWriter{w: w}
				if !tc.chunked && tc.status != http.StatusNoContent {
					dw.Header().Set("Content-Length", strconv.Itoa(len(tc.body)))
				}
				dw.WriteHeader(tc.status)
				if tc.chunked {
					_ = http.NewResponseController(dw).Flush()
					<-releaseBody
					_, _ = dw.Write(tc.body[:9])
					_ = http.NewResponseController(dw).Flush()
					_, _ = dw.Write(tc.body[9:])
				} else if len(tc.body) > 0 {
					_, _ = dw.Write(tc.body)
				}
			}))
			defer srv.Close()

			type result struct {
				status     int
				cl         int64
				body       []byte
				sawCleanup bool
				err        error
			}
			resCh := make(chan result, 1)
			drain := func(resp *http.Response, prefix []byte) {
				rest, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				resCh <- result{resp.StatusCode, resp.ContentLength, append(prefix, rest...), cleanupDone.Load(), err}
			}
			switch {
			case tc.chunked:
				resp := must(srv.Client().Get(srv.URL))
				close(releaseBody)
				go drain(resp, nil)
			case len(tc.body) > 2048:
				resp := must(srv.Client().Get(srv.URL))
				prefix := make([]byte, 4096)
				orFail(t, func() error { _, err := io.ReadFull(resp.Body, prefix); return err }())
				go drain(resp, prefix)
			default:
				go func() {
					resp, err := srv.Client().Get(srv.URL)
					if err != nil {
						resCh <- result{err: err}
						return
					}
					drain(resp, nil)
				}()
			}

			<-cleanupEntered
			select {
			case res := <-resCh:
				t.Fatalf("EOF arrived before cleanup finished (status=%d len=%d)", res.status, len(res.body))
			default:
			}
			close(releaseCleanup)
			res := <-resCh
			orFail(t, res.err)
			if !res.sawCleanup {
				t.Fatal("EOF arrived before cleanup completed")
			}
			if res.status != tc.status || res.cl != tc.wantContentLength || !bytes.Equal(res.body, tc.body) {
				t.Fatalf("got status=%d cl=%d len=%d, want status=%d cl=%d len=%d", res.status, res.cl, len(res.body), tc.status, tc.wantContentLength, len(tc.body))
			}
		})
	}
}

func TestSnapshotWaitsForRepatchBeforeEOF(t *testing.T) {
	largeExport := bytes.Repeat([]byte("tar-data"), 4096)
	commitResp := []byte(`{"Id":"sha256:final"}`)
	patchedCertTar := asTar(t, "cert.pem", string(PEM), "")

	for _, tc := range []struct {
		name, method, path string
		body               []byte
		wantCL             int64
	}{
		{"Export", http.MethodGet, "/containers/abc/export", largeExport, -1},
		{"Commit", http.MethodPost, "/commit?container=abc", commitResp, int64(len(commitResp))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctp := must(NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{}))
			hdr := tar.Header{Name: "cert.pem", Mode: 0o644}
			p := must(newPatch(
				&dockerfs.File{Path: "/etc/ssl/cert.pem", Metadata: hdr},
				&dockerfs.File{Path: "/etc/ssl/cert.pem", Metadata: hdr, Contents: PEM},
			))
			ctp.patchMap["def"] = &patchSet{Mutex: new(sync.Mutex), Patches: []patch{*p}}

			var snapshotted, repatched atomic.Bool
			repatchStarted, releaseRepatch := make(chan struct{}), make(chan struct{})
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/containers/abc/json":
					_, _ = w.Write([]byte(`{"Id":"def"}`))
				case "/containers/def/archive":
					if r.Method == http.MethodGet {
						_, _ = w.Write(patchedCertTar)
						return
					}
					_, _ = io.Copy(io.Discard, r.Body)
					if snapshotted.Load() {
						close(repatchStarted)
						<-releaseRepatch
						repatched.Store(true)
					}
				case "/containers/abc/export", "/commit":
					_, _ = io.Copy(io.Discard, r.Body)
					snapshotted.Store(true)
					w.Header().Set("Content-Length", strconv.Itoa(len(tc.body)))
					_, _ = w.Write(tc.body)
				default:
					http.Error(w, "unexpected "+r.Method+" "+r.RequestURI, http.StatusInternalServerError)
				}
			}))
			defer backend.Close()

			proxySrv := httptest.NewServer(must(ctp.NewProxyServer(backend.URL)))
			defer proxySrv.Close()

			type result struct {
				status     int
				cl         int64
				body       []byte
				sawRepatch bool
				err        error
			}
			resCh := make(chan result, 1)
			go func() {
				resp, err := proxySrv.Client().Do(must(http.NewRequest(tc.method, proxySrv.URL+tc.path, http.NoBody)))
				if err != nil {
					resCh <- result{err: err}
					return
				}
				b, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				resCh <- result{resp.StatusCode, resp.ContentLength, b, repatched.Load(), err}
			}()

			<-repatchStarted
			select {
			case res := <-resCh:
				t.Fatalf("EOF arrived before repatch finished (status=%d len=%d)", res.status, len(res.body))
			default:
			}
			close(releaseRepatch)
			res := <-resCh
			orFail(t, res.err)
			if !res.sawRepatch {
				t.Fatal("EOF arrived before repatch completed")
			}
			if res.status != http.StatusOK || res.cl != tc.wantCL || !bytes.Equal(res.body, tc.body) {
				t.Fatalf("got status=%d cl=%d len=%d, want status=200 cl=%d len=%d", res.status, res.cl, len(res.body), tc.wantCL, len(tc.body))
			}
		})
	}
}

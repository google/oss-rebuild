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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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

func setupProxy(t *testing.T, sockName string, dtp *ContainerTruststorePatcher) net.Conn {
	t.Helper()
	c, err := net.Dial("unix", sockName)
	orFail(t, err)
	clientIn, clientOut := net.Pipe()
	go dtp.proxyRequest(clientOut, c)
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

func TestAddBinding(t *testing.T) {
	for _, tc := range [](struct {
		Body []byte
		Src  string
		Dest string
		Mode string
		Want []byte
	}){
		{[]byte(`{}`), "a", "b", "ro", []byte(`{"HostConfig":{"Binds":["a:b:ro"]}}`)},
		{[]byte(`{"HostConfig":null}`), "a", "b", "ro", []byte(`{"HostConfig":{"Binds":["a:b:ro"]}}`)},
		{[]byte(`{"HostConfig":{}}`), "a", "b", "ro", []byte(`{"HostConfig":{"Binds":["a:b:ro"]}}`)},
		{[]byte(`{"HostConfig":{"Binds":[]}}`), "a", "b", "ro", []byte(`{"HostConfig":{"Binds":["a:b:ro"]}}`)},
		{[]byte(`{"HostConfig":{"Binds":["1:2:ro"]}}`), "a", "b", "ro", []byte(`{"HostConfig":{"Binds":["1:2:ro","a:b:ro"]}}`)},
	} {
		got, err := addBinding(tc.Body, tc.Src, tc.Dest, tc.Mode)
		if err != nil {
			t.Fatalf("addBinding(%s, %v, %v, %v): got=%s, want=%s", tc.Body, tc.Src, tc.Dest, tc.Mode, err, tc.Want)
		}
		if bytes.Compare(tc.Want, got) != 0 {
			t.Fatalf("addBinding(%s, %v, %v, %v): got=%s, want=%s", tc.Body, tc.Src, tc.Dest, tc.Mode, got, tc.Want)
		}
	}
}

func TestGetNetwork(t *testing.T) {
	testCases := []struct {
		name         string
		imageSpec    []byte
		wantNetwork  string
		wantErr      bool
		wantNotExist bool
	}{
		{
			name:        "Valid network mode",
			imageSpec:   []byte(`{"HostConfig": {"NetworkMode": "bridge"}}`),
			wantNetwork: "bridge",
		},
		{
			name:         "Missing HostConfig",
			imageSpec:    []byte(`{}`),
			wantErr:      true,
			wantNotExist: true,
		},
		{
			name:         "Missing NetworkMode",
			imageSpec:    []byte(`{"HostConfig": {}}`),
			wantErr:      true,
			wantNotExist: true,
		},
		{
			name:         "Null spec",
			imageSpec:    []byte(`null`),
			wantErr:      true,
			wantNotExist: true,
		},
		{
			name:      "Invalid JSON",
			imageSpec: []byte(`{"HostConfig": {`),
			wantErr:   true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gotNetwork, err := getNetwork(tc.imageSpec)
			if (err != nil) != tc.wantErr {
				t.Errorf("getNetwork() error = %v, wantErr %v", err, tc.wantErr)
				return
			}
			if errors.Is(err, fs.ErrNotExist) != tc.wantNotExist {
				t.Errorf("getNetwork() error = %v, wantNotExist %v", err, tc.wantNotExist)
			}
			if gotNetwork != tc.wantNetwork {
				t.Errorf("getNetwork() = %v, want %v", gotNetwork, tc.wantNetwork)
			}
		})
	}
}

func TestSetNetwork(t *testing.T) {
	testCases := []struct {
		name       string
		imageSpec  []byte
		newNetwork string
		wantSpec   []byte
		wantErr    bool
	}{
		{
			name:       "Set new network",
			imageSpec:  []byte(`{"HostConfig": {"NetworkMode": "bridge"}}`),
			newNetwork: "host",
			wantSpec:   []byte(`{"HostConfig":{"NetworkMode":"host"}}`),
		},
		{
			name:       "Add network",
			imageSpec:  []byte(`{"HostConfig": {}}`),
			newNetwork: "host",
			wantSpec:   []byte(`{"HostConfig":{"NetworkMode":"host"}}`),
		},
		{
			name:       "Missing HostConfig",
			imageSpec:  []byte(`{}`),
			newNetwork: "host",
			wantSpec:   []byte(`{"HostConfig":{"NetworkMode":"host"}}`),
		},
		{
			name:       "Clears stale EndpointsConfig",
			imageSpec:  []byte(`{"HostConfig":{"NetworkMode":"default"},"NetworkingConfig":{"EndpointsConfig":{"default":{}}}}`),
			newNetwork: "container:build",
			wantSpec:   []byte(`{"HostConfig":{"NetworkMode":"container:build"},"NetworkingConfig":{}}`),
		},
		{
			name:       "Null spec",
			imageSpec:  []byte(`null`),
			newNetwork: "host",
			wantErr:    true,
		},
		{
			name:       "Invalid JSON",
			imageSpec:  []byte(`{"HostConfig": {`),
			newNetwork: "host",
			wantErr:    true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gotSpec, err := setNetwork(tc.imageSpec, tc.newNetwork)
			if (err != nil) != tc.wantErr {
				t.Errorf("setNetwork() error = %v, wantErr %v", err, tc.wantErr)
				return
			}
			if tc.wantErr {
				return
			}
			if !bytes.Equal(gotSpec, tc.wantSpec) {
				t.Errorf("setNetwork() = %s, want %s", gotSpec, tc.wantSpec)
			}
		})
	}
}

func TestGetEnvVar(t *testing.T) {
	for _, tc := range [](struct {
		Body    []byte
		Var     string
		Want    string
		WantErr error
	}){
		{[]byte(`{}`), "FOO", "", fs.ErrNotExist},
		{[]byte(`{"Env":["BAR="]}`), "FOO", "", fs.ErrNotExist},
		{[]byte(`{"Env":["FOO="]}`), "FOO", "", nil},
		{[]byte(`{"Env":["FOO=a"]}`), "FOO", "a", nil},
		{[]byte(`{"Env":["FOO='a'"]}`), "FOO", "'a'", nil},
		{[]byte(`{"Env":["FOO='a'", "FOO='b'"]}`), "FOO", "'b'", nil},
	} {
		got, err := getEnvVar(tc.Body, tc.Var)
		if tc.WantErr != nil {
			if err.Error() != tc.WantErr.Error() {
				t.Fatalf("getEnvVar(%s, %v): got=%s, want=%s", tc.Body, tc.Var, err, tc.Want)
			}
		}
		if strings.Compare(tc.Want, got) != 0 {
			t.Fatalf("getEnvVars(%s, %v): got=%s, want=%s", tc.Body, tc.Var, got, tc.Want)
		}
	}
}

func TestAddEnvVars(t *testing.T) {
	for _, tc := range [](struct {
		Body []byte
		Vars []string
		Want []byte
	}){
		{[]byte(`{}`), []string{"FOO="}, []byte(`{"Env":["FOO="]}`)},
		{[]byte(`{"Env":null}`), []string{"FOO="}, []byte(`{"Env":["FOO="]}`)},
		{[]byte(`{"Env":[]}`), []string{"FOO="}, []byte(`{"Env":["FOO="]}`)},
		{[]byte(`{"Env":["BAR="]}`), []string{"FOO="}, []byte(`{"Env":["BAR=","FOO="]}`)},
		{[]byte(`{"Env":[]}`), []string{"FOO=", "BAR="}, []byte(`{"Env":["FOO=","BAR="]}`)},
		{[]byte(`{"Env":[]}`), []string{"FOO=foo"}, []byte(`{"Env":["FOO=foo"]}`)},
	} {
		got, err := addEnvVars(tc.Body, tc.Vars)
		if err != nil {
			t.Fatalf("addEnvVars(%s, %v): got=%s, want=%s", tc.Body, tc.Vars, err, tc.Want)
		}
		if bytes.Compare(tc.Want, got) != 0 {
			t.Fatalf("addEnvVars(%s, %v): got=%s, want=%s", tc.Body, tc.Vars, got, tc.Want)
		}
	}
}

func TestRemoveEnvVars(t *testing.T) {
	for _, tc := range [](struct {
		Body []byte
		Vars []string
		Want []byte
	}){
		{[]byte(`{}`), []string{"FOO"}, []byte(`{}`)},
		{[]byte(`{"Env":[]}`), []string{"FOO"}, []byte(`{"Env":[]}`)},
		{[]byte(`{"Env":["FOO="]}`), []string{"FOO"}, []byte(`{"Env":[]}`)},
		{[]byte(`{"Env":["FOO=","BAR="]}`), []string{"FOO"}, []byte(`{"Env":["BAR="]}`)},
		{[]byte(`{"Env":["BAR=","FOO="]}`), []string{"FOO"}, []byte(`{"Env":["BAR="]}`)},
		{[]byte(`{"Env":["BAR=","FOO="]}`), []string{"FOO", "BAR"}, []byte(`{"Env":[]}`)},
		{[]byte(`{"Env":["BAR=old","BAR=new","FOO=new"]}`), []string{"BAR", "FOO"}, []byte(`{"Env":["BAR=old"]}`)},
		{[]byte(`{"Env":["BAR=","BAZ=","FOO="]}`), []string{"BAR"}, []byte(`{"Env":["BAZ=","FOO="]}`)},
		{[]byte(`{"Env":["FOO=foo"]}`), []string{"FOO=foo"}, []byte(`{"Env":[]}`)},
		{[]byte(`{"Env":["FOO=foo"]}`), []string{"FOO=bar"}, []byte(`{"Env":["FOO=foo"]}`)},
		{[]byte(`{"Env":["FOO=old","FOO=new"]}`), []string{"FOO=old"}, []byte(`{"Env":["FOO=new"]}`)},
	} {
		got, err := removeEnvVars(tc.Body, tc.Vars)
		if err != nil {
			t.Fatalf("removeEnvVars(%s, %v): got=%s, want=%s", tc.Body, tc.Vars, err, tc.Want)
		}
		if bytes.Compare(tc.Want, got) != 0 {
			t.Fatalf("removeEnvVars(%s, %v): got=%s, want=%s", tc.Body, tc.Vars, got, tc.Want)
		}
	}
}

func TestContainerInfoHasMountFor(t *testing.T) {
	for _, tc := range []struct {
		name       string
		info       containerInfo
		targetPath string
		want       bool
	}{
		{
			name: "Mount exact match",
			info: containerInfo{
				Mounts: []struct {
					Destination string `json:"Destination"`
					Type        string `json:"Type"`
				}{
					{Destination: "/var/cache/proxy.crt", Type: "bind"},
				},
			},
			targetPath: "/var/cache/proxy.crt",
			want:       true,
		},
		{
			name: "Mount parent directory match",
			info: containerInfo{
				Mounts: []struct {
					Destination string `json:"Destination"`
					Type        string `json:"Type"`
				}{
					{Destination: "/var/cache", Type: "volume"},
				},
			},
			targetPath: "/var/cache/proxy.crt",
			want:       true,
		},
		{
			name: "Mount root match",
			info: containerInfo{
				Mounts: []struct {
					Destination string `json:"Destination"`
					Type        string `json:"Type"`
				}{
					{Destination: "/var", Type: "volume"},
				},
			},
			targetPath: "/var/cache/proxy.crt",
			want:       true,
		},
		{
			name: "Mount prefix substring non-match",
			info: containerInfo{
				Mounts: []struct {
					Destination string `json:"Destination"`
					Type        string `json:"Type"`
				}{
					{Destination: "/var/cache2", Type: "volume"},
				},
			},
			targetPath: "/var/cache/proxy.crt",
			want:       false,
		},
		{
			name: "HostConfig.Binds exact match",
			info: containerInfo{
				HostConfig: struct {
					Binds []string `json:"Binds"`
				}{
					Binds: []string{"proxy-vol:/var/cache/proxy.crt:rw"},
				},
			},
			targetPath: "/var/cache/proxy.crt",
			want:       true,
		},
		{
			name: "HostConfig.Binds parent directory match",
			info: containerInfo{
				HostConfig: struct {
					Binds []string `json:"Binds"`
				}{
					Binds: []string{"/tmp/host-cache:/var/cache:ro"},
				},
			},
			targetPath: "/var/cache/proxy.crt",
			want:       true,
		},
		{
			name: "HostConfig.Binds no match",
			info: containerInfo{
				HostConfig: struct {
					Binds []string `json:"Binds"`
				}{
					Binds: []string{"/etc/hosts:/etc/hosts:ro"},
				},
			},
			targetPath: "/var/cache/proxy.crt",
			want:       false,
		},
		{
			name: "HostConfig.Binds malformed",
			info: containerInfo{
				HostConfig: struct {
					Binds []string `json:"Binds"`
				}{
					Binds: []string{"invalid-bind-entry"},
				},
			},
			targetPath: "/var/cache/proxy.crt",
			want:       false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.info.HasMountFor(tc.targetPath)
			if got != tc.want {
				t.Errorf("HasMountFor(%q) = %v, want %v", tc.targetPath, got, tc.want)
			}
		})
	}
}

func TestGetImageName(t *testing.T) {
	for _, tc := range []struct {
		name      string
		imageSpec []byte
		want      string
	}{
		{
			name:      "Valid image specified",
			imageSpec: []byte(`{"Image": "ubuntu:22.04"}`),
			want:      "ubuntu:22.04",
		},
		{
			name:      "Custom tagged image",
			imageSpec: []byte(`{"Image": "ghcr.io/org/repo:v1.2.3"}`),
			want:      "ghcr.io/org/repo:v1.2.3",
		},
		{
			name:      "No image field",
			imageSpec: []byte(`{"Entrypoint": ["/bin/sh"]}`),
			want:      "",
		},
		{
			name:      "Invalid json",
			imageSpec: []byte(`{invalid-json`),
			want:      "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := getImageName(tc.imageSpec)
			if got != tc.want {
				t.Errorf("getImageName() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProxyPrePopulatesVolumeOnCreate(t *testing.T) {
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{})
	sock := tempSocketName(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	wants := []httpCall{
		// Ping daemon.
		{"/_ping", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Client creates container (returns 201 Created).
		{"/containers/create?name=my-app", http.Response{StatusCode: http.StatusCreated, Body: asBody([]byte(`{"Id": "app-id"}`))}},
		// Pre-population creates helper container.
		{"/containers/create", http.Response{StatusCode: http.StatusCreated, Body: asBody([]byte(`{"Id": "helper-id"}`))}},
		// Pre-population starts helper container.
		{"/containers/helper-id/start", http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}},
		// Pre-population checks and writes proxy cert into helper container.
		{"/containers/helper-id/archive?path=/var/cache/proxy.crt", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/helper-id/archive?path=/var/cache", http.Response{StatusCode: http.StatusOK}},
		// Pre-population stops helper container.
		{"/containers/helper-id/stop", http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}},
		// Helper container cleanup (defer DELETE).
		{"/containers/helper-id?v=1&force=1", http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}},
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
	req, err = http.NewRequest(http.MethodPost, "/containers/create?name=my-app", asBody([]byte(`{"Image": "golang:1.22", "HostConfig": {}}`)))
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	respCh := make(chan *http.Response, 1)
	errCh := make(chan error, 1)
	go func() {
		r, err := http.ReadResponse(bufio.NewReader(clientIn), req)
		if err == nil && r.Body != nil {
			io.ReadAll(r.Body)
			r.Body.Close()
		}
		respCh <- r
		errCh <- err
	}()
	orFail(t, <-outcome) // POST /containers/create?name=my-app
	orFail(t, <-outcome) // POST /containers/create (helper)
	orFail(t, <-outcome) // POST /containers/helper-id/start
	orFail(t, <-outcome) // HEAD /containers/helper-id/archive?path=/var/cache/proxy.crt
	orFail(t, <-outcome) // PUT /containers/helper-id/archive?path=/var/cache
	orFail(t, <-outcome) // POST /containers/helper-id/stop
	orFail(t, <-outcome) // DELETE /containers/helper-id?v=1&force=1
	orFail(t, <-errCh)
	resp = <-respCh
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusCreated, resp.StatusCode)
	}
}

func TestProxyPrePopulatesVolumeWithJavaTruststore(t *testing.T) {
	ctp, _ := NewContainerTruststorePatcher(CERT, ContainerTruststorePatcherOpts{JavaTruststoreEnvVar: true})
	sock := tempSocketName(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	wants := []httpCall{
		// Ping daemon.
		{"/_ping", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
		// Client creates container (returns 201 Created).
		{"/containers/create?name=java-app", http.Response{StatusCode: http.StatusCreated, Body: asBody([]byte(`{"Id": "app-id"}`))}},
		// Pre-population creates helper container.
		{"/containers/create", http.Response{StatusCode: http.StatusCreated, Body: asBody([]byte(`{"Id": "helper-id"}`))}},
		// Pre-population starts helper container.
		{"/containers/helper-id/start", http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}},
		// Pre-population checks and writes proxy cert into helper container.
		{"/containers/helper-id/archive?path=/var/cache/proxy.crt", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/helper-id/archive?path=/var/cache", http.Response{StatusCode: http.StatusOK}},
		// Pre-population checks and writes JKS cert into helper container.
		{"/containers/helper-id/archive?path=/var/cache/proxy.crt.jks", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/helper-id/archive?path=/var/cache", http.Response{StatusCode: http.StatusOK}},
		// Pre-population stops helper container.
		{"/containers/helper-id/stop", http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}},
		// Helper container cleanup (defer DELETE).
		{"/containers/helper-id?v=1&force=1", http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}},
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
	req, err = http.NewRequest(http.MethodPost, "/containers/create?name=java-app", asBody([]byte(`{"Image": "maven:3.8", "HostConfig": {}}`)))
	orFail(t, err)
	orFail(t, req.Write(clientIn))
	respCh := make(chan *http.Response, 1)
	errCh := make(chan error, 1)
	go func() {
		r, err := http.ReadResponse(bufio.NewReader(clientIn), req)
		if err == nil && r.Body != nil {
			io.ReadAll(r.Body)
			r.Body.Close()
		}
		respCh <- r
		errCh <- err
	}()
	orFail(t, <-outcome) // POST /containers/create?name=java-app
	orFail(t, <-outcome) // POST /containers/create (helper)
	orFail(t, <-outcome) // POST /containers/helper-id/start
	orFail(t, <-outcome) // HEAD /containers/helper-id/archive?path=/var/cache/proxy.crt
	orFail(t, <-outcome) // PUT /containers/helper-id/archive?path=/var/cache
	orFail(t, <-outcome) // HEAD /containers/helper-id/archive?path=/var/cache/proxy.crt.jks
	orFail(t, <-outcome) // PUT /containers/helper-id/archive?path=/var/cache
	orFail(t, <-outcome) // POST /containers/helper-id/stop
	orFail(t, <-outcome) // DELETE /containers/helper-id?v=1&force=1
	orFail(t, <-errCh)
	resp = <-respCh
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("Unexpected return code: want=%d got=%d", http.StatusCreated, resp.StatusCode)
	}
}

func TestPatchOnStartSkipsPrePopulatedVolume(t *testing.T) {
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
		// Start container: /containers/abc/json returns Mounts containing /var/cache.
		{"/containers/abc/json", http.Response{StatusCode: http.StatusOK, Body: asBody([]byte(`{"Id": "def", "Mounts": [{"Destination": "/var/cache", "Type": "volume"}]}`))}},
		// Notice: HEAD/PUT /var/cache/proxy.crt is NOT called!
		{"/containers/def/archive?path=/kaniko", http.Response{StatusCode: http.StatusNotFound}},
		{"/containers/def/archive?path=/etc/os-release", http.Response{StatusCode: http.StatusOK, Header: osHeader}},
		{"/containers/def/archive?path=/etc/os-release", http.Response{StatusCode: http.StatusOK, Body: osTar}},
		{"/containers/def/archive?path=/etc/ssl/cert.pem", http.Response{StatusCode: http.StatusOK, Header: certHeader}},
		{"/containers/def/archive?path=/etc/ssl/cert.pem", http.Response{StatusCode: http.StatusOK, Body: certTar}},
		{"/containers/def/archive?path=/etc/ssl", http.Response{StatusCode: http.StatusOK, Body: http.NoBody}},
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

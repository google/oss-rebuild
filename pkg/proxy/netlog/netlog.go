// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package netlog

import (
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/elazarl/goproxy"
)

type HTTPRequestLog struct {
	Method   string    `json:"Method"`
	Scheme   string    `json:"Scheme"`
	Host     string    `json:"Host"`
	Path     string    `json:"Path"`
	PeerPort string    `json:"PeerPort,omitempty"`
	Time     time.Time `json:"Time,omitempty"`
}

type DNSRequestLog struct {
	Name string    `json:"Name"`
	Type string    `json:"Type"`
	Time time.Time `json:"Time,omitempty"`
}

type NetworkActivityLog struct {
	HTTPRequests []HTTPRequestLog
	DNSRequests  []DNSRequestLog `json:"DNSRequests,omitempty"`
}

func CaptureActivityLog(t *goproxy.ProxyHttpServer, mx *sync.Mutex) *NetworkActivityLog {
	httpReqs := make(chan HTTPRequestLog, 10)
	t.OnRequest().DoFunc(func(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Request, *http.Response) {
		// Schema-less requests will be raw HTTP requests with relative URLs.
		if req.URL.Scheme == "" {
			req.URL.Scheme = "http"
			req.URL.Host = req.Host
		}
		// Only retain non-standard port numbers from Host.
		host, port, err := net.SplitHostPort(req.URL.Host)
		if err != nil || !((port == "80" && req.URL.Scheme == "http") || (port == "443" && req.URL.Scheme == "https")) {
			host = req.URL.Host
		}
		_, peerPort, _ := net.SplitHostPort(req.RemoteAddr)
		httpReqs <- HTTPRequestLog{
			Method:   req.Method,
			Scheme:   req.URL.Scheme,
			Host:     host,
			Path:     req.URL.EscapedPath(),
			PeerPort: peerPort,
			Time:     time.Now(),
		}
		return req, nil
	})
	netlog := new(NetworkActivityLog)
	// Initialize slice to avoid serializing as null.
	netlog.HTTPRequests = []HTTPRequestLog{}
	go func() {
		for {
			select {
			case httpReq := <-httpReqs:
				mx.Lock()
				netlog.HTTPRequests = append(netlog.HTTPRequests, httpReq)
				mx.Unlock()
			}
		}
	}()
	return netlog
}

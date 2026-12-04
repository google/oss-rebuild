// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package httpx

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
)

// BoundEndpointTransport routes HTTP requests to a fixed unix, tcp, http, or https endpoint.
type BoundEndpointTransport struct {
	*http.Transport
	Endpoint *url.URL
}

func newUnixEndpointTransport(transport *http.Transport, sockPath string) *BoundEndpointTransport {
	dialContext := transport.DialContext
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialContext(ctx, "unix", sockPath)
	}
	transport.Proxy = nil
	transport.ForceAttemptHTTP2 = false
	return &BoundEndpointTransport{
		Transport: transport,
		Endpoint:  &url.URL{Scheme: "http", Host: "localhost"},
	}
}

// NewBoundEndpointTransport creates a BoundEndpointTransport for endpointURL.
func NewBoundEndpointTransport(endpointURL string) (*BoundEndpointTransport, error) {
	if endpointURL == "" {
		return nil, errors.New("empty endpoint")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Treat scheme-less paths as raw unix socket paths without URL parsing.
	if before, _, hasColon := strings.Cut(endpointURL, ":"); !hasColon || strings.Contains(before, "/") {
		return newUnixEndpointTransport(transport, endpointURL), nil
	}
	parsedURL, err := url.Parse(endpointURL)
	if err != nil {
		return nil, err
	}
	if parsedURL.RawQuery != "" || parsedURL.ForceQuery || parsedURL.Fragment != "" {
		return nil, fmt.Errorf("endpoint %q must not include query or fragment", endpointURL)
	}
	dialContext := transport.DialContext
	switch parsedURL.Scheme {
	case "unix":
		if parsedURL.Host != "" {
			return nil, fmt.Errorf("unix endpoint %q must not include a host", endpointURL)
		}
		sockPath := cmp.Or(parsedURL.Path, parsedURL.Opaque)
		if sockPath == "" {
			return nil, fmt.Errorf("missing socket path in endpoint %q", endpointURL)
		}
		return newUnixEndpointTransport(transport, sockPath), nil
	case "tcp":
		if parsedURL.Hostname() == "" {
			return nil, fmt.Errorf("missing host in endpoint %q", endpointURL)
		}
		addr := net.JoinHostPort(parsedURL.Hostname(), cmp.Or(parsedURL.Port(), "80"))
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialContext(ctx, "tcp", addr)
		}
		transport.Proxy = nil
		transport.ForceAttemptHTTP2 = false
		parsedURL.Scheme = "http"
	case "http", "https":
		if parsedURL.Hostname() == "" {
			return nil, fmt.Errorf("missing host in endpoint %q", endpointURL)
		}
	default:
		return nil, fmt.Errorf("unsupported endpoint scheme %q", parsedURL.Scheme)
	}
	return &BoundEndpointTransport{
		Transport: transport,
		Endpoint:  parsedURL,
	}, nil
}

// ResolveURL maps ref's path and query onto the bound endpoint URL.
func (t *BoundEndpointTransport) ResolveURL(ref *url.URL) *url.URL {
	base := *t.Endpoint
	if base.Path == "" {
		base.Path = "/"
	}
	// Clean ref's path rooted at "/" so ".." segments cannot escape base.Path.
	rel := path.Clean("/" + ref.EscapedPath())
	if strings.HasSuffix(ref.Path, "/") && !strings.HasSuffix(rel, "/") {
		rel += "/"
	}
	out := base.JoinPath(rel)
	out.RawQuery = ref.RawQuery
	out.ForceQuery = ref.ForceQuery
	return out
}

// BoundEndpointClient is an HTTP client bound to a fixed endpoint.
type BoundEndpointClient struct {
	client    BasicClient
	transport *BoundEndpointTransport
}

var _ BasicClient = &BoundEndpointClient{}

// NewBoundEndpointClient creates a BoundEndpointClient backed by transport.
func NewBoundEndpointClient(transport *BoundEndpointTransport) *BoundEndpointClient {
	return &BoundEndpointClient{
		client: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		transport: transport,
	}
}

// Get issues a GET request to rawRef on the bound endpoint.
func (c *BoundEndpointClient) Get(rawRef string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, rawRef, nil)
	if err != nil {
		return nil, err
	}
	return c.Do(req)
}

// Head issues a HEAD request to rawRef on the bound endpoint.
func (c *BoundEndpointClient) Head(rawRef string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodHead, rawRef, nil)
	if err != nil {
		return nil, err
	}
	return c.Do(req)
}

// Post issues a POST request to rawRef on the bound endpoint.
func (c *BoundEndpointClient) Post(rawRef, contentType string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, rawRef, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	return c.Do(req)
}

// PostForm issues a URL-encoded form POST request to rawRef on the bound endpoint.
func (c *BoundEndpointClient) PostForm(rawRef string, data url.Values) (*http.Response, error) {
	return c.Post(rawRef, "application/x-www-form-urlencoded", strings.NewReader(data.Encode()))
}

// Do sends req to the bound endpoint without mutating req.
func (c *BoundEndpointClient) Do(req *http.Request) (*http.Response, error) {
	if req.URL == nil {
		return nil, errors.New("http: nil Request.URL")
	}
	outReq := req.Clone(req.Context())
	outReq.URL = c.transport.ResolveURL(req.URL)
	outReq.Host = outReq.URL.Host
	outReq.RequestURI = ""
	return c.client.Do(outReq)
}

// CloseIdleConnections closes any idle connections on the underlying transport.
func (c *BoundEndpointClient) CloseIdleConnections() {
	c.transport.CloseIdleConnections()
}

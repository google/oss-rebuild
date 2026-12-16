// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

// Package httpegress provides a client constructor for building an HTTP Client for making requests to external services.
package httpegress

import (
	"context"
	"flag"
	"net/http"
	"net/url"

	"github.com/google/oss-rebuild/internal/gateway"
	"github.com/google/oss-rebuild/internal/httpx"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/pkg/errors"
	"google.golang.org/api/idtoken"
)

// Config is the configuration for building an HTTP egress client.
type Config struct {
	GatewayURL string
	// Host identifies this client in the User-Agent sent to external APIs:
	// a deployment's var.host, or "localbuild" for anonymous local traffic.
	// Required as rebuild.UserAgent formats it.
	Host string
}

// RegisterFlags registers the flags for building an HTTP egress client.
func (cfg *Config) RegisterFlags(fs *flag.FlagSet) {
	fs.StringVar(&cfg.GatewayURL, "gateway-url", "", "if provided, the gateway service to use to access external HTTP APIs")
	fs.StringVar(&cfg.Host, "host", "localbuild", "identity used in the User-Agent when contacting external HTTP APIs")
}

// MakeClient creates a new HTTP BasicClient for making egress requests.
func MakeClient(ctx context.Context, cfg Config) (httpx.BasicClient, error) {
	if cfg.Host == "" {
		return nil, errors.New("egress client requires a Host for the User-Agent")
	}
	var client httpx.BasicClient = &httpx.WithUserAgent{
		BasicClient: http.DefaultClient,
		UserAgent:   rebuild.UserAgent(cfg.Host),
	}
	if cfg.GatewayURL != "" {
		c, err := idtoken.NewClient(ctx, cfg.GatewayURL)
		if err != nil {
			return nil, errors.Wrap(err, "initializing identity client")
		}
		u, err := url.Parse(cfg.GatewayURL)
		if err != nil {
			return nil, errors.Wrap(err, "parsing gateway URL")
		}
		return &gateway.Client{RedirectClient: client, IDClient: c, URL: u}, nil
	}
	return client, nil
}

// WithoutRedirects returns a shallow copy of c that returns redirect responses
// directly instead of following them. It supports *http.Client and the wrapper
// types returned by MakeClient.
func WithoutRedirects(c httpx.BasicClient) (httpx.BasicClient, error) {
	switch c := c.(type) {
	case *http.Client:
		if c == nil {
			return nil, errors.New("nil http client")
		}
		cp := *c
		cp.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		return &cp, nil
	case *httpx.WithUserAgent:
		if c == nil {
			return nil, errors.New("nil http client")
		}
		inner, err := WithoutRedirects(c.BasicClient)
		if err != nil {
			return nil, err
		}
		return &httpx.WithUserAgent{BasicClient: inner, UserAgent: c.UserAgent}, nil
	case *gateway.Client:
		if c == nil {
			return nil, errors.New("nil http client")
		}
		inner, err := WithoutRedirects(c.RedirectClient)
		if err != nil {
			return nil, err
		}
		return &gateway.Client{RedirectClient: inner, IDClient: c.IDClient, URL: c.URL}, nil
	default:
		return nil, errors.Errorf("unsupported client type %T", c)
	}
}

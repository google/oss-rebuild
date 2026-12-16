// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package httpegress

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/oss-rebuild/internal/gateway"
	"github.com/google/oss-rebuild/internal/httpx"
	"github.com/google/oss-rebuild/internal/httpx/httpxtest"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
)

func TestWithoutRedirects(t *testing.T) {
	var hitTarget, hitGateway bool
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/new", http.StatusMovedPermanently)
			return
		}
		hitTarget = true
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitGateway = true
		http.Redirect(w, r, r.URL.Query().Get("uri"), http.StatusFound)
	}))
	defer gw.Close()
	gwURL, err := url.Parse(gw.URL)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	egress, err := MakeClient(context.Background(), Config{Host: "localbuild"})
	if err != nil {
		t.Fatalf("MakeClient: %v", err)
	}
	wantUA := rebuild.UserAgent("localbuild")
	doHead := func(t *testing.T, c httpx.BasicClient) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodHead, srv.URL+"/old", nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, tc := range []struct {
		name        string
		client      httpx.BasicClient
		wantUA      string
		wantGateway bool
	}{
		{name: "HTTPClient", client: &http.Client{}},
		{name: "MakeClient", client: egress, wantUA: wantUA},
		{name: "GatewayClient", client: &gateway.Client{RedirectClient: egress, IDClient: gw.Client(), URL: gwURL}, wantUA: wantUA, wantGateway: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hitTarget, hitGateway, gotUA = false, false, ""
			got, err := WithoutRedirects(tc.client)
			if err != nil {
				t.Fatalf("WithoutRedirects: %v", err)
			}
			if status := doHead(t, got); status != http.StatusMovedPermanently {
				t.Errorf("copy StatusCode = %d, want %d", status, http.StatusMovedPermanently)
			}
			if hitTarget {
				t.Error("copy followed redirect to target")
			}
			if hitGateway != tc.wantGateway {
				t.Errorf("hitGateway = %v, want %v", hitGateway, tc.wantGateway)
			}
			if tc.wantUA != "" && gotUA != tc.wantUA {
				t.Errorf("User-Agent = %q, want %q", gotUA, tc.wantUA)
			}
			if status := doHead(t, tc.client); status != http.StatusOK || !hitTarget {
				t.Errorf("original StatusCode = %d, hitTarget = %v, want 200 and true", status, hitTarget)
			}
		})
	}
}

func TestWithoutRedirectsErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client httpx.BasicClient
	}{
		{name: "Nil", client: nil},
		{name: "TypedNilHTTPClient", client: (*http.Client)(nil)},
		{name: "TypedNilWithUserAgent", client: (*httpx.WithUserAgent)(nil)},
		{name: "TypedNilGatewayClient", client: (*gateway.Client)(nil)},
		{name: "Unsupported", client: &httpxtest.MockClient{}},
		{name: "WrappedUnsupported", client: &httpx.WithUserAgent{BasicClient: &httpxtest.MockClient{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := WithoutRedirects(tc.client); err == nil {
				t.Errorf("WithoutRedirects() = %T, want error", got)
			}
		})
	}
}

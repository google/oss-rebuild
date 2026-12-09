// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package netlog

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/elazarl/goproxy"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

func TestCaptureActivityLog(t *testing.T) {
	p := goproxy.NewProxyHttpServer()
	var mx sync.Mutex
	act := CaptureActivityLog(p, &mx)
	p.OnRequest().DoFunc(func(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Request, *http.Response) {
		return req, goproxy.NewResponse(req, goproxy.ContentTypeText, http.StatusOK, "ok")
	})

	for _, tc := range []struct {
		name   string
		method string
		target string
		want   HTTPRequestLog
	}{
		{
			name:   "DefaultPortStripped",
			method: http.MethodGet,
			target: "https://pypi.org:443/simple/requests/",
			want: HTTPRequestLog{
				Method: http.MethodGet,
				Scheme: "https",
				Host:   "pypi.org",
				Path:   "/simple/requests/",
			},
		},
		{
			name:   "NonStandardPortRetained",
			method: http.MethodPost,
			target: "http://example.com:8080/upload?part=1",
			want: HTTPRequestLog{
				Method: http.MethodPost,
				Scheme: "http",
				Host:   "example.com:8080",
				Path:   "/upload",
			},
		},
		{
			name:   "EncodedHashPreserved",
			method: http.MethodGet,
			target: "http://registry.npmjs.org/lodash%23/../left-pad/-/left-pad-1.3.0.tgz",
			want: HTTPRequestLog{
				Method: http.MethodGet,
				Scheme: "http",
				Host:   "registry.npmjs.org",
				Path:   "/lodash%23/../left-pad/-/left-pad-1.3.0.tgz",
			},
		},
		{
			name:   "EncodedQuestionMarkPreserved",
			method: http.MethodGet,
			target: "http://registry.npmjs.org/lodash%3F/../left-pad/-/left-pad-1.3.0.tgz?foo=1",
			want: HTTPRequestLog{
				Method: http.MethodGet,
				Scheme: "http",
				Host:   "registry.npmjs.org",
				Path:   "/lodash%3F/../left-pad/-/left-pad-1.3.0.tgz",
			},
		},
		{
			name:   "EncodedScopedSlashPreserved",
			method: http.MethodGet,
			target: "http://registry.npmjs.org/@babel%2fcore/-/core-7.24.0.tgz",
			want: HTTPRequestLog{
				Method: http.MethodGet,
				Scheme: "http",
				Host:   "registry.npmjs.org",
				Path:   "/@babel%2fcore/-/core-7.24.0.tgz",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mx.Lock()
			act.HTTPRequests = act.HTTPRequests[:0]
			mx.Unlock()

			req := httptest.NewRequest(tc.method, tc.target, nil)
			req.RemoteAddr = "127.0.0.1:43210"
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, req)

			deadline := time.Now().Add(time.Second)
			var got []HTTPRequestLog
			for time.Now().Before(deadline) {
				mx.Lock()
				got = append([]HTTPRequestLog(nil), act.HTTPRequests...)
				mx.Unlock()
				if len(got) > 0 {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if len(got) != 1 {
				t.Fatalf("got %d logged requests, want 1", len(got))
			}
			tc.want.PeerPort = "43210"
			if diff := cmp.Diff(tc.want, got[0], cmpopts.IgnoreFields(HTTPRequestLog{}, "Time")); diff != "" {
				t.Errorf("HTTPRequestLog mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

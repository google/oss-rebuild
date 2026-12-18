// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package agentapiservice

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/oss-rebuild/internal/db"
	"github.com/google/oss-rebuild/internal/gcsx/gcsxtest"
	"github.com/google/oss-rebuild/pkg/archive"
	"github.com/google/oss-rebuild/pkg/archive/archivetest"
	"github.com/google/oss-rebuild/pkg/build"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/google/oss-rebuild/pkg/rebuild/schema"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestReserveIteration(t *testing.T) {
	ctx := context.Background()
	sessions := db.NewMemorySessions()
	now := time.Now().UTC()
	for _, s := range []schema.AgentSession{
		{ID: "running", Status: schema.AgentSessionStatusRunning, MaxIterations: 2},
		{ID: "done", Status: schema.AgentSessionStatusCompleted, MaxIterations: 2},
	} {
		if err := sessions.Insert(ctx, s); err != nil {
			t.Fatalf("seed %s: %v", s.ID, err)
		}
	}
	// Numbers are claimed in sequence up to the limit.
	for want := 1; want <= 2; want++ {
		s, err := reserveIteration(ctx, sessions, "running", now)
		if err != nil {
			t.Fatalf("reserve %d: %v", want, err)
		}
		if s.IterationCount != want {
			t.Errorf("reserve %d: IterationCount = %d", want, s.IterationCount)
		}
	}
	stored, err := sessions.Get(ctx, "running")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stored.IterationCount != 2 || !stored.Updated.Equal(now) {
		t.Errorf("stored session = %+v", stored)
	}
	for _, tc := range []struct {
		name, session string
		code          codes.Code
	}{
		{"limit reached", "running", codes.FailedPrecondition},
		{"not running", "done", codes.FailedPrecondition},
		{"missing", "missing", codes.NotFound},
	} {
		_, err := reserveIteration(ctx, sessions, tc.session, now)
		if status.Code(err) != tc.code {
			t.Errorf("%s: err = %v, want %s", tc.name, err, tc.code)
		}
	}
	// A refused reservation leaves the count untouched.
	if stored, _ = sessions.Get(ctx, "running"); stored.IterationCount != 2 {
		t.Errorf("refused reservation changed IterationCount to %d", stored.IterationCount)
	}
}

func TestBuildTimeout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		seconds int
		want    time.Duration
	}{
		{"Unset", 0, schema.AgentBuildTimeoutMax},
		{"RaisedToTheFloor", 60, buildTimeoutMin},
		{"WithinBounds", 20 * 60, 20 * time.Minute},
		{"CappedAtTheMax", 3 * 60 * 60, schema.AgentBuildTimeoutMax},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildTimeout(tc.seconds); got != tc.want {
				t.Errorf("buildTimeout(%d) = %s, want %s", tc.seconds, got, tc.want)
			}
		})
	}
}

type fakeExecutor struct {
	build.Executor
	start func(context.Context, rebuild.Input, build.Options) (build.Handle, error)
}

func (f fakeExecutor) Start(ctx context.Context, in rebuild.Input, opts build.Options) (build.Handle, error) {
	return f.start(ctx, in, opts)
}

type fakeHandle struct {
	build.Handle
	result build.Result
}

func (f fakeHandle) Wait(context.Context) (build.Result, error) { return f.result, nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAgentCreateIteration(t *testing.T) {
	target := rebuild.Target{Ecosystem: rebuild.NPM, Package: "pkg", Version: "1.0.0", Artifact: "pkg-1.0.0.tgz"}
	makeTgz := func(body string) []byte {
		t.Helper()
		buf, err := archivetest.TgzFile([]archive.TarEntry{{Header: &tar.Header{Name: "package/index.js", Size: int64(len(body)), Mode: 0o644}, Body: []byte(body)}})
		if err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	upstream := makeTgz("a")
	mismatched := makeTgz("b")
	const (
		tarballURL = "https://registry.npmjs.org/pkg/-/pkg-1.0.0.tgz"
		metaJSON   = `{"name":"pkg","version":"1.0.0","dist":{"tarball":"` + tarballURL + `"},"repository":{"type":"git","url":"https://github.com/org/pkg"}}`
		netlogJSON = `{"HTTPRequests":[{"Method":"POST","Scheme":"https","Host":"github.com","Path":"/org/pkg/git-upload-pack"}]}`
	)
	httpClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case "https://registry.npmjs.org/pkg/1.0.0":
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(metaJSON)), Header: http.Header{}}, nil
		case tarballURL:
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(upstream)), Header: http.Header{}}, nil
		default:
			return nil, errors.New("unexpected request: " + r.URL.String())
		}
	})}
	strat := new(schema.NewStrategyOneOf(&rebuild.ManualStrategy{
		Location: rebuild.Location{Repo: "https://github.com/org/pkg", Ref: "0123456789abcdef0123456789abcdef01234567"},
		Build:    "npm pack",
	}))
	for _, tc := range []struct {
		name       string
		rebuild    []byte
		resultErr  error
		wantStatus string
		wantPolicy schema.PolicyStatus
	}{
		{name: "MatchingBuild", rebuild: upstream, wantStatus: schema.AgentIterationStatusSuccess, wantPolicy: schema.PolicyStatusApproved},
		{name: "MismatchedBuild", rebuild: mismatched, wantStatus: schema.AgentIterationStatusFailed},
		{name: "FailedBuild", resultErr: errors.New("build failed"), wantStatus: schema.AgentIterationStatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.WithValue(t.Context(), rebuild.HTTPBasicClientID, httpClient)
			sessions := db.NewMemorySessions()
			iterations := db.NewMemoryIterations()
			if err := sessions.Insert(ctx, schema.AgentSession{ID: "s1", Target: target, Status: schema.AgentSessionStatusRunning, MaxIterations: 2}); err != nil {
				t.Fatal(err)
			}
			gcs := gcsxtest.NewServer(t, nil)
			var gotOpts build.Options
			deps := &AgentCreateIterationDeps{
				Sessions:       sessions,
				Iterations:     iterations,
				GCSClient:      gcs.Client,
				MetadataBucket: "meta",
				PrebuildConfig: rebuild.PrebuildConfig{Bucket: "prebuild", Dir: "v1"},
				HTTPClient:     httpClient,
				Executor: fakeExecutor{start: func(_ context.Context, _ rebuild.Input, opts build.Options) (build.Handle, error) {
					gotOpts = opts
					if tc.rebuild != nil {
						gcs.Put(opts.Resources.AssetStore.URL(rebuild.RebuildAsset.For(target)).Path, string(tc.rebuild))
						gcs.Put(opts.Resources.AssetStore.URL(rebuild.ProxyNetlogAsset.For(target)).Path, netlogJSON)
					}
					return fakeHandle{result: build.Result{Error: tc.resultErr}}, nil
				}},
			}
			resp, err := AgentCreateIteration(ctx, schema.AgentCreateIterationRequest{SessionID: "s1", Strategy: strat}, deps)
			if err != nil {
				t.Fatalf("AgentCreateIteration() error = %v", err)
			}
			if !gotOpts.UseNetworkProxy {
				t.Error("UseNetworkProxy = false, want true")
			}
			if got, want := gotOpts.Resources.ToolURLs[build.ProxyTool], "gs://prebuild/v1/proxy"; got != want {
				t.Errorf("ProxyTool = %q, want %q", got, want)
			}
			if resp.Iteration.PolicyResult != nil {
				t.Errorf("response PolicyResult = %+v, want nil", resp.Iteration.PolicyResult)
			}
			stored, err := iterations.Get(ctx, db.IterationKey{SessionID: "s1", ID: resp.IterationID})
			if err != nil {
				t.Fatal(err)
			}
			if stored.Status != tc.wantStatus {
				t.Errorf("stored Status = %q, want %q", stored.Status, tc.wantStatus)
			}
			if tc.wantPolicy == "" {
				if stored.PolicyResult != nil {
					t.Errorf("stored PolicyResult = %+v, want nil", stored.PolicyResult)
				}
			} else if stored.PolicyResult == nil || stored.PolicyResult.Status != tc.wantPolicy {
				t.Errorf("stored PolicyResult = %+v, want status %q", stored.PolicyResult, tc.wantPolicy)
			}
		})
	}
	t.Run("MissingHTTPClientFailsBeforeReserve", func(t *testing.T) {
		ctx := t.Context()
		sessions := db.NewMemorySessions()
		if err := sessions.Insert(ctx, schema.AgentSession{ID: "s1", Target: target, Status: schema.AgentSessionStatusRunning, MaxIterations: 2}); err != nil {
			t.Fatal(err)
		}
		_, err := AgentCreateIteration(ctx, schema.AgentCreateIterationRequest{SessionID: "s1", Strategy: strat}, &AgentCreateIterationDeps{Sessions: sessions, Iterations: db.NewMemoryIterations()})
		if status.Code(err) != codes.Internal {
			t.Fatalf("err = %v, want Internal", err)
		}
		if s, err := sessions.Get(ctx, "s1"); err != nil || s.IterationCount != 0 {
			t.Errorf("session = (%+v, %v), want IterationCount 0", s, err)
		}
	})
}

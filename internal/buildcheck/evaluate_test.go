// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package buildcheck

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/go-git/go-billy/v5/memfs"
	"github.com/google/go-cmp/cmp"
	"github.com/google/oss-rebuild/pkg/proxy/netlog"
	"github.com/google/oss-rebuild/pkg/rebuild/npm"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/google/oss-rebuild/pkg/rebuild/schema"
	"github.com/pkg/errors"
)

type stubRebuilder struct {
	rebuild.Rebuilder
	repo string
	err  error
}

func (s stubRebuilder) InferRepo(context.Context, rebuild.Target, rebuild.RegistryMux) (string, error) {
	return s.repo, s.err
}

type stubStrategy struct {
	rebuild.Strategy
	err error
}

func (s stubStrategy) GenerateFor(rebuild.Target, rebuild.BuildEnv) (rebuild.Instructions, error) {
	return rebuild.Instructions{}, s.err
}

type stubAssetStore struct {
	r   io.Reader
	err error
}

func (s stubAssetStore) Reader(context.Context, rebuild.Asset) (io.ReadCloser, error) {
	if s.err != nil {
		return nil, s.err
	}
	return io.NopCloser(s.r), nil
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func writeTestNetlog(t *testing.T, target rebuild.Target, act netlog.NetworkActivityLog) rebuild.LocatableAssetStore {
	t.Helper()
	store := rebuild.NewFilesystemAssetStore(memfs.New())
	w, err := store.Writer(context.Background(), rebuild.ProxyNetlogAsset.For(target))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(w).Encode(act); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestEvaluate(t *testing.T) {
	target := rebuild.Target{Ecosystem: rebuild.NPM, Package: "lodash", Version: "4.17.21", Artifact: "lodash-4.17.21.tgz"}
	const wantRepo = "https://github.com/lodash/lodash"
	cleanLog := netlog.NetworkActivityLog{
		HTTPRequests: []netlog.HTTPRequestLog{
			{Method: http.MethodGet, Scheme: "https", Host: "github.com", Path: "/lodash/lodash/info/refs"},
			{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/lodash/lodash/git-upload-pack"},
			{Method: http.MethodGet, Scheme: "https", Host: "storage.googleapis.com", Path: "/bootstrap/abc/timewarp"},
		},
	}
	cleanStore := writeTestNetlog(t, target, cleanLog)
	typedStrat := &npm.NPMPackBuild{
		Location:   rebuild.Location{Repo: wantRepo, Ref: testCommit},
		NPMVersion: "10.0.0",
	}
	manualStrat := &rebuild.ManualStrategy{
		Location: rebuild.Location{Repo: wantRepo, Ref: testCommit},
		Deps:     "# comment\nnpm ci",
		Build:    "npm pack",
	}
	for _, tc := range []struct {
		name        string
		strategy    rebuild.Strategy
		repo        string
		repoErr     error
		store       rebuild.ReadOnlyAssetStore
		wantStatus  schema.PolicyStatus
		wantReasons []string
	}{
		{
			name:       "TypedStrategyApproved",
			strategy:   typedStrat,
			repo:       wantRepo,
			store:      cleanStore,
			wantStatus: schema.PolicyStatusApproved,
		},
		{
			name:       "ManualStrategyApproved",
			strategy:   manualStrat,
			repo:       wantRepo,
			store:      cleanStore,
			wantStatus: schema.PolicyStatusApproved,
		},
		{
			name:        "UnverifiedRepoHeld",
			strategy:    manualStrat,
			store:       cleanStore,
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"unverified_repo_origin"},
		},
		{
			name:        "RepoLookupErrorHeld",
			strategy:    manualStrat,
			repoErr:     errors.New("registry unavailable"),
			store:       cleanStore,
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"repo_lookup_error:registry unavailable", "unverified_repo_origin"},
		},
		{
			name:        "MissingStrategyHeld",
			store:       cleanStore,
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"missing_strategy"},
		},
		{
			name:        "GenerateErrorReturnsEarly",
			strategy:    stubStrategy{err: errors.New("bad template")},
			repoErr:     errors.New("unused"),
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"unsupported_strategy:buildcheck.stubStrategy", "generate_error:bad template"},
		},
		{
			name:        "MissingNetlogStoreHeld",
			strategy:    manualStrat,
			repo:        wantRepo,
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"netlog_read_error:missing netlog store"},
		},
		{
			name:        "NetlogOpenErrorHeld",
			strategy:    manualStrat,
			repo:        wantRepo,
			store:       stubAssetStore{err: errors.New("not found")},
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"netlog_read_error:opening netlog: not found"},
		},
		{
			name:        "NetlogReadErrorHeld",
			strategy:    manualStrat,
			repo:        wantRepo,
			store:       stubAssetStore{r: iotest.ErrReader(errors.New("io reset"))},
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"netlog_read_error:reading netlog: io reset"},
		},
		{
			name:        "NetlogTooLargeHeld",
			strategy:    manualStrat,
			repo:        wantRepo,
			store:       stubAssetStore{r: zeroReader{}},
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"netlog_too_large"},
		},
		{
			name:        "NetlogDecodeErrorHeld",
			strategy:    manualStrat,
			repo:        wantRepo,
			store:       stubAssetStore{r: strings.NewReader("{")},
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"netlog_read_error:decoding netlog: unexpected end of JSON input"},
		},
		{
			name:     "NetlogDenialHeld",
			strategy: manualStrat,
			repo:     wantRepo,
			store: writeTestNetlog(t, target, netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodGet, Scheme: "https", Host: "evil.example", Path: "/x"},
				},
			}),
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"unclassified_url:evil.example/x", "missing_source_git_fetch"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now().UTC()
				got := Evaluate(context.Background(), target, tc.strategy, EvaluateDeps{
					Store:          tc.store,
					Rebuilder:      stubRebuilder{repo: tc.repo, err: tc.repoErr},
					PrebuildBucket: "bootstrap",
				})
				if got.Status != tc.wantStatus {
					t.Errorf("Status = %s, want %s (reasons=%v)", got.Status, tc.wantStatus, got.Reasons)
				}
				if diff := cmp.Diff(tc.wantReasons, got.Reasons); diff != "" {
					t.Errorf("Reasons mismatch (-want +got):\n%s", diff)
				}
				if !got.Evaluated.Equal(now) || got.Evaluated.Location() != time.UTC {
					t.Errorf("Evaluated = %v, want %v", got.Evaluated, now)
				}
			})
		})
	}
}

type funcHTTPClient func(*http.Request) (*http.Response, error)

func (f funcHTTPClient) Do(req *http.Request) (*http.Response, error) { return f(req) }

func TestEvaluateRenamedRepoRedirects(t *testing.T) {
	target := rebuild.Target{Ecosystem: rebuild.CratesIO, Package: "borsh", Version: "0.10.3", Artifact: "borsh-0.10.3.crate"}
	writeNetlog := func(t *testing.T, target rebuild.Target, host, repoPath string) rebuild.LocatableAssetStore {
		t.Helper()
		return writeTestNetlog(t, target, netlog.NetworkActivityLog{
			HTTPRequests: []netlog.HTTPRequestLog{
				{Method: http.MethodGet, Scheme: "https", Host: host, Path: "/" + repoPath + "/info/refs"},
				{Method: http.MethodPost, Scheme: "https", Host: host, Path: "/" + repoPath + "/git-upload-pack"},
			},
		})
	}
	type hop struct {
		status   int
		location string
		finalURL string
	}
	for _, tc := range []struct {
		name        string
		inferRepo   string
		stratHost   string
		stratPath   string
		hops        map[string]hop
		wantStatus  schema.PolicyStatus
		wantReasons []string
		wantCalls   int
	}{
		{
			name:      "SingleHop301Approved",
			inferRepo: "https://github.com/nearprotocol/borsh",
			stratHost: "github.com",
			stratPath: "near/borsh-rs",
			hops: map[string]hop{
				"https://github.com/nearprotocol/borsh": {status: http.StatusMovedPermanently, location: "https://github.com/near/borsh-rs"},
			},
			wantStatus: schema.PolicyStatusApproved,
			wantCalls:  1,
		},
		{
			name:      "Relative308Approved",
			inferRepo: "https://github.com/nearprotocol/borsh",
			stratHost: "github.com",
			stratPath: "near/borsh-rs",
			hops: map[string]hop{
				"https://github.com/nearprotocol/borsh": {status: http.StatusPermanentRedirect, location: "/near/borsh-rs.git"},
			},
			wantStatus: schema.PolicyStatusApproved,
			wantCalls:  1,
		},
		{
			name:      "ChainedSameHostRenameApproved",
			inferRepo: "https://github.com/nearprotocol/borsh",
			stratHost: "github.com",
			stratPath: "near/borsh-rs",
			hops: map[string]hop{
				"https://github.com/nearprotocol/borsh": {status: http.StatusMovedPermanently, location: "https://github.com/near/borsh"},
				"https://github.com/near/borsh":         {status: http.StatusMovedPermanently, location: "https://github.com/near/borsh-rs"},
			},
			wantStatus: schema.PolicyStatusApproved,
			wantCalls:  2,
		},
		{
			name:      "AutoFollowed200Rejected",
			inferRepo: "https://github.com/rust-lang-nursery/rust-clippy",
			stratHost: "github.com",
			stratPath: "rust-lang/rust-clippy",
			hops: map[string]hop{
				"https://github.com/rust-lang-nursery/rust-clippy": {status: http.StatusOK, finalURL: "https://github.com/rust-lang/rust-clippy"},
			},
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"repo_mismatch:https://github.com/rust-lang/rust-clippy!=https://github.com/rust-lang-nursery/rust-clippy"},
			wantCalls:   1,
		},
		{
			name:      "TemporaryRedirectRejected",
			inferRepo: "https://github.com/nearprotocol/borsh",
			stratHost: "github.com",
			stratPath: "near/borsh-rs",
			hops: map[string]hop{
				"https://github.com/nearprotocol/borsh": {status: http.StatusFound, location: "https://github.com/near/borsh-rs"},
			},
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"repo_mismatch:https://github.com/near/borsh-rs!=https://github.com/nearprotocol/borsh"},
			wantCalls:   1,
		},
		{
			name:      "CrossHostRedirectRejected",
			inferRepo: "https://github.com/nearprotocol/borsh",
			stratHost: "github.com",
			stratPath: "near/borsh-rs",
			hops: map[string]hop{
				"https://github.com/nearprotocol/borsh": {status: http.StatusMovedPermanently, location: "https://evil.example.com/near/borsh-rs"},
			},
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"repo_mismatch:https://github.com/near/borsh-rs!=https://github.com/nearprotocol/borsh"},
			wantCalls:   1,
		},
		{
			name:      "InvalidRedirectTargetRejected",
			inferRepo: "https://github.com/nearprotocol/borsh",
			stratHost: "github.com",
			stratPath: "near/borsh-rs",
			hops: map[string]hop{
				"https://github.com/nearprotocol/borsh": {status: http.StatusMovedPermanently, location: "https://github.com/near/borsh-rs/tree/main"},
			},
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"repo_mismatch:https://github.com/near/borsh-rs!=https://github.com/nearprotocol/borsh"},
			wantCalls:   1,
		},
		{
			name:      "HopLimitExceededHeld",
			inferRepo: "https://github.com/near/r0",
			stratHost: "github.com",
			stratPath: "near/r6",
			hops: map[string]hop{
				"https://github.com/near/r0": {status: http.StatusMovedPermanently, location: "https://github.com/near/r1"},
				"https://github.com/near/r1": {status: http.StatusMovedPermanently, location: "https://github.com/near/r2"},
				"https://github.com/near/r2": {status: http.StatusMovedPermanently, location: "https://github.com/near/r3"},
				"https://github.com/near/r3": {status: http.StatusMovedPermanently, location: "https://github.com/near/r4"},
				"https://github.com/near/r4": {status: http.StatusMovedPermanently, location: "https://github.com/near/r5"},
				"https://github.com/near/r5": {status: http.StatusMovedPermanently, location: "https://github.com/near/r6"},
			},
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"repo_mismatch:https://github.com/near/r6!=https://github.com/near/r0"},
			wantCalls:   maxRepoRedirectHops,
		},
		{
			name:        "CrossHostStrategyNotProbed",
			inferRepo:   "https://github.com/nearprotocol/borsh",
			stratHost:   "gitlab.com",
			stratPath:   "near/borsh",
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"repo_mismatch:https://gitlab.com/near/borsh!=https://github.com/nearprotocol/borsh"},
			wantCalls:   0,
		},
		{
			name:        "UnknownGitHostNotProbed",
			inferRepo:   "https://git.internal.example/old/borsh",
			stratHost:   "git.internal.example",
			stratPath:   "new/borsh",
			wantStatus:  schema.PolicyStatusHeld,
			wantReasons: []string{"repo_mismatch:https://git.internal.example/new/borsh!=https://git.internal.example/old/borsh"},
			wantCalls:   0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			client := funcHTTPClient(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != http.MethodHead {
					t.Errorf("unexpected method %s", req.Method)
				}
				h, ok := tc.hops[req.URL.String()]
				if !ok {
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
				respReq := req
				if h.finalURL != "" {
					u, err := url.Parse(h.finalURL)
					if err != nil {
						t.Fatal(err)
					}
					respReq = req.Clone(req.Context())
					respReq.URL = u
				}
				hdr := http.Header{}
				if h.location != "" {
					hdr.Set("Location", h.location)
				}
				return &http.Response{
					StatusCode: h.status,
					Header:     hdr,
					Request:    respReq,
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			})
			strat := &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "https://" + tc.stratHost + "/" + tc.stratPath, Ref: testCommit},
				Build:    "cargo package",
			}
			got := Evaluate(context.Background(), target, strat, EvaluateDeps{
				Store:          writeNetlog(t, target, tc.stratHost, tc.stratPath),
				Rebuilder:      stubRebuilder{repo: tc.inferRepo},
				PrebuildBucket: "bootstrap",
				HTTPClient:     client,
			})
			if got.Status != tc.wantStatus {
				t.Errorf("Status = %s, want %s (reasons=%v)", got.Status, tc.wantStatus, got.Reasons)
			}
			if diff := cmp.Diff(tc.wantReasons, got.Reasons); diff != "" {
				t.Errorf("Reasons mismatch (-want +got):\n%s", diff)
			}
			if calls != tc.wantCalls {
				t.Errorf("probe calls = %d, want %d", calls, tc.wantCalls)
			}
		})
	}
}

func TestValidateSameHostRepoURL(t *testing.T) {
	for _, tc := range []struct {
		host string
		raw  string
		want string
	}{
		{"github.com", "https://GitHub.com:443/Near/Borsh.git/", "https://github.com/near/borsh"},
		{"gitlab.com", "https://gitlab.com/group/sub/repo", "https://gitlab.com/group/sub/repo"},
		{"gitlab.com", "https://gitlab.com/group/repo/-/tree/main", ""},
		{"gitlab.com", "https://gitlab.com/group/repo/issues", ""},
		{"github.com", "https://github.com/login", ""},
		{"github.com", "https://github.com/login/repo?return_to=x", ""},
		{"github.com", "https://github.com/org/repo?", ""},
		{"github.com", "https://github.com/org/repo#frag", ""},
		{"github.com", "https://github.com/sponsors/user", ""},
		{"github.com", "https://github.com/org/repo%23extra", ""},
		{"github.com", "https://github.com/org/.git", ""},
		{"github.com", "https://github.com/org/..git", ""},
		{"github.com", "https://github.com:/org/repo", ""},
		{"github.com", "http://github.com/org/repo", ""},
		{"github.com", "https://user@github.com/org/repo", ""},
		{"github.com", "https://gitlab.com/org/repo", ""},
		{"git.example.com", "https://git.example.com/org/repo", ""},
	} {
		u, err := url.Parse(tc.raw)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", tc.raw, err)
		}
		if got := validateSameHostRepoURL(tc.host, u); got != tc.want {
			t.Errorf("validateSameHostRepoURL(%q, %q) = %q, want %q", tc.host, tc.raw, got, tc.want)
		}
	}
}

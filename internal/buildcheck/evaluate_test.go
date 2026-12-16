// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package buildcheck

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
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

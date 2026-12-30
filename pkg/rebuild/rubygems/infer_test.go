// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package rubygems

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/oss-rebuild/internal/gitx"
	"github.com/google/oss-rebuild/internal/gitx/gitxtest"
	"github.com/google/oss-rebuild/internal/httpx/httpxtest"
	"github.com/google/oss-rebuild/pkg/archive"
	"github.com/google/oss-rebuild/pkg/archive/archivetest"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	reg "github.com/google/oss-rebuild/pkg/registry/rubygems"
	"github.com/pkg/errors"
)

func TestInferStrategy(t *testing.T) {
	const gemRepo = `commits:
  - id: initial
    tag: v1.0.0
    files:
      test-gem.gemspec: ""
`
	for _, tc := range []struct {
		name           string
		pkg            string
		version        string
		repoYAML       string
		versionDetail  string // JSON for /api/v2/rubygems/{name}/versions/{version}.json
		gemBody        string
		hintFn         func(commitHash string) rebuild.Strategy
		wantCommitID   string
		wantStrategyFn func(commitHash string) rebuild.Strategy
		wantErr        bool
		wantNoRef      string // commit a NO_REF error is located at
	}{
		{
			name:    "basic",
			pkg:     "test-gem",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial
    tag: v1.0.0
    files:
      test-gem.gemspec: |
        Gem::Specification.new do |s|
          s.name = 'test-gem'
          s.version = '1.0.0'
        end
      lib/test_gem.rb: |
        module TestGem; end
`,
			versionDetail: `{"name":"test-gem","version":"1.0.0","platform":"ruby","sha":"abc","version_created_at":"2023-06-01T00:00:00Z"}`,
			wantCommitID:  "initial",
			wantStrategyFn: func(commitHash string) rebuild.Strategy {
				return &GemBuild{
					Location: rebuild.Location{
						Repo: "https://github.com/test-org/test-gem",
						Ref:  commitHash,
					},
					RubyVersion:  "3.3.11",
					Gemspec:      "test-gem.gemspec",
					RegistryTime: must(parseTime("2023-06-01T00:00:00Z")),
				}
			},
		},
		{
			name:    "gemspec in subdirectory found by grep",
			pkg:     "minitest",
			version: "5.20.0",
			repoYAML: `commits:
  - id: initial
    tag: v5.20.0
    files:
      subdir/minitest.gemspec: |
        Gem::Specification.new do |s|
          s.name = 'minitest'
          s.version = '5.20.0'
        end
      subdir/lib/minitest.rb: |
        module Minitest; end
`,
			versionDetail: `{"name":"minitest","version":"5.20.0","platform":"ruby","sha":"def","version_created_at":"2023-09-06T00:00:00Z"}`,
			wantCommitID:  "initial",
			wantStrategyFn: func(commitHash string) rebuild.Strategy {
				return &GemBuild{
					Location: rebuild.Location{
						Repo: "https://github.com/test-org/test-gem",
						Ref:  commitHash,
						Dir:  "subdir",
					},
					RubyVersion:  "3.3.11",
					Gemspec:      "minitest.gemspec",
					RegistryTime: must(parseTime("2023-09-06T00:00:00Z")),
				}
			},
		},
		{
			name:    "well-known path disambiguates sibling gemspecs",
			pkg:     "concurrent-ruby",
			version: "1.2.2",
			repoYAML: `commits:
  - id: initial
    tag: v1.2.2
    files:
      concurrent-ruby.gemspec: |
        Gem::Specification.new do |s|
          s.name = 'concurrent-ruby'
          s.version = '1.2.2'
        end
      concurrent-ruby-ext.gemspec: |
        Gem::Specification.new do |s|
          s.name = 'concurrent-ruby-ext'
          s.version = '1.2.2'
        end
      lib/concurrent-ruby.rb: |
        module Concurrent; end
`,
			versionDetail: `{"name":"concurrent-ruby","version":"1.2.2","platform":"ruby","sha":"ghi","version_created_at":"2023-02-24T00:00:00Z"}`,
			wantCommitID:  "initial",
			wantStrategyFn: func(commitHash string) rebuild.Strategy {
				return &GemBuild{
					Location: rebuild.Location{
						Repo: "https://github.com/test-org/test-gem",
						Ref:  commitHash,
					},
					RubyVersion:  "3.3.11",
					Gemspec:      "concurrent-ruby.gemspec",
					RegistryTime: must(parseTime("2023-02-24T00:00:00Z")),
				}
			},
		},
		{
			name:    "LocationHint.Dir wins over gemspec discovery",
			pkg:     "test-gem",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial
    tag: v1.0.0
    files:
      discovered/test-gem.gemspec: |
        Gem::Specification.new do |s|
          s.name = 'test-gem'
          s.version = '1.0.0'
        end
      explicit/lib/test_gem.rb: |
        module TestGem; end
`,
			versionDetail: `{"name":"test-gem","version":"1.0.0","platform":"ruby","sha":"abc","version_created_at":"2023-06-01T00:00:00Z"}`,
			wantCommitID:  "initial",
			hintFn: func(commitHash string) rebuild.Strategy {
				return &rebuild.LocationHint{Location: rebuild.Location{Ref: commitHash, Dir: "explicit"}}
			},
			wantStrategyFn: func(commitHash string) rebuild.Strategy {
				return &GemBuild{
					Location: rebuild.Location{
						Repo: "https://github.com/test-org/test-gem",
						Ref:  commitHash,
						Dir:  "explicit",
					},
					RubyVersion:  "3.3.11",
					RegistryTime: must(parseTime("2023-06-01T00:00:00Z")),
				}
			},
		},
		{
			name:    "no matching tag",
			pkg:     "test-gem",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial
    time: 2023-01-01T00:00:00Z
    files:
      test-gem.gemspec: |
        Gem::Specification.new do |s|
          s.name = 'test-gem'
          s.version = '1.0.0'
        end
  - id: later
    parent: initial
    time: 2024-01-01T00:00:00Z
`,
			versionDetail: `{"name":"test-gem","version":"1.0.0","platform":"ruby","sha":"abc","version_created_at":"2023-06-01T00:00:00Z"}`,
			wantErr:       true,
			wantNoRef:     "initial",
		},
		{
			name:          "ValidRubygemsVersion",
			pkg:           "test-gem",
			version:       "1.0.0",
			repoYAML:      gemRepo,
			versionDetail: `{"name":"test-gem","version":"1.0.0","platform":"ruby","sha":"abc","version_created_at":"2026-12-24T00:00:00Z"}`,
			gemBody: must(archivetest.TarFile([]archive.TarEntry{{
				Header: &tar.Header{Name: "metadata.gz"},
				Body:   must(archivetest.GzFile([]byte("rubygems_version: 3.7.2\n"), gzip.Header{})).Bytes(),
			}})).String(),
			wantCommitID: "initial",
			wantStrategyFn: func(commitHash string) rebuild.Strategy {
				return &GemBuild{
					Location:        rebuild.Location{Repo: "https://github.com/test-org/test-gem", Ref: commitHash},
					RubyVersion:     "3.4.11",
					RubygemsVersion: "3.7.2",
					Gemspec:         "test-gem.gemspec",
					RegistryTime:    must(parseTime("2026-12-24T00:00:00Z")),
				}
			},
		},
		{
			name:          "InvalidRubygemsVersionFallsBack",
			pkg:           "test-gem",
			version:       "1.0.0",
			repoYAML:      gemRepo,
			versionDetail: `{"name":"test-gem","version":"1.0.0","platform":"ruby","sha":"abc","version_created_at":"2026-12-24T00:00:00Z"}`,
			gemBody: must(archivetest.TarFile([]archive.TarEntry{{
				Header: &tar.Header{Name: "metadata.gz"},
				Body:   must(archivetest.GzFile([]byte("rubygems_version: \"4.1.0; echo untrusted\"\n"), gzip.Header{})).Bytes(),
			}})).String(),
			wantCommitID: "initial",
			wantStrategyFn: func(commitHash string) rebuild.Strategy {
				return &GemBuild{
					Location:     rebuild.Location{Repo: "https://github.com/test-org/test-gem", Ref: commitHash},
					RubyVersion:  "3.3.11",
					Gemspec:      "test-gem.gemspec",
					RegistryTime: must(parseTime("2026-12-24T00:00:00Z")),
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			repo, err := gitxtest.CreateRepoFromYAML(tc.repoYAML, nil)
			if err != nil {
				t.Fatalf("CreateRepoFromYAML: %v", err)
			}
			target := rebuild.Target{
				Ecosystem: rebuild.RubyGems,
				Package:   tc.pkg,
				Version:   tc.version,
			}
			target.Artifact = ArtifactName(target)
			// Mock the registry: Version call and Artifact call (for gem spec).
			mux := rebuild.RegistryMux{RubyGems: reg.HTTPRegistry{Client: &httpxtest.MockClient{
				Calls: []httpxtest.Call{
					{
						URL: fmt.Sprintf("https://rubygems.org/api/v2/rubygems/%s/versions/%s.json", tc.pkg, tc.version),
						Response: &http.Response{
							StatusCode: 200,
							Body:       httpxtest.Body(tc.versionDetail),
						},
					},
					{
						URL: fmt.Sprintf("https://rubygems.org/gems/%s-%s.gem", tc.pkg, tc.version),
						Response: &http.Response{
							StatusCode: 200,
							Body:       httpxtest.Body(tc.gemBody), // Empty body fails gracefully in parseUpstreamGemSpec
						},
					},
				},
				URLValidator: httpxtest.NewURLValidator(t),
			}}}
			var hint rebuild.Strategy
			if tc.hintFn != nil {
				hint = tc.hintFn(repo.Commits[tc.wantCommitID].String())
			}
			s, err := Rebuilder{}.InferStrategy(ctx, target, mux, &rebuild.RepoConfig{
				Repo: gitx.Repo{Repository: repo.Repository, Storer: repo.Storer},
				URI:  "https://github.com/test-org/test-gem",
			}, hint)
			if tc.wantErr {
				if err == nil {
					t.Errorf("InferStrategy expected error, got %v", s)
				}
				if tc.wantNoRef != "" {
					var located *rebuild.InferenceError
					if !errors.As(err, &located) {
						t.Fatalf("InferStrategy() error = %v, want a located error", err)
					}
					want := rebuild.InferenceErrorDetail{Location: rebuild.Location{Repo: "https://github.com/test-org/test-gem", Ref: repo.Commits[tc.wantNoRef].String()}, Published: must(parseTime("2023-06-01T00:00:00Z")), Kind: rebuild.FailureNoRef}
					if diff := cmp.Diff(want, located.Detail); diff != "" {
						t.Errorf("detail mismatch (-want +got):\n%s", diff)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("InferStrategy failed: %v", err)
			}
			commitHash := repo.Commits[tc.wantCommitID].String()
			want := tc.wantStrategyFn(commitHash)
			if diff := cmp.Diff(want, s); diff != "" {
				t.Errorf("InferStrategy mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func must[T any](t T, err error) T {
	if err != nil {
		panic(err)
	}
	return t
}

func parseTime(s string) (t time.Time, err error) {
	return time.Parse(time.RFC3339, s)
}

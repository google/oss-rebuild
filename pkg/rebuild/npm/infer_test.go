// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package npm

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/oss-rebuild/internal/gitx"
	"github.com/google/oss-rebuild/internal/gitx/gitxtest"
	"github.com/google/oss-rebuild/internal/httpx/httpxtest"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	reg "github.com/google/oss-rebuild/pkg/registry/npm"
	"github.com/msuozzo/go-git2"
)

func TestPickNodeRelease(t *testing.T) {
	tests := []struct {
		name        string
		npmVersion  string
		nodeVersion string
		published   time.Time
		want        string
		wantErr     bool
	}{
		{
			name: "missing version before the table uses the earliest release",
			want: "10.16.0",
		},
		{
			name:      "missing version uses the newest LTS release at the publish time",
			published: must(time.Parse(time.DateOnly, "2023-10-07")),
			want:      "20.8.0",
		},
		{
			name:      "missing version skips the current line",
			published: must(time.Parse(time.DateOnly, "2020-11-01")),
			want:      "14.15.0",
		},
		{
			name:       "lerna user agent names the node",
			npmVersion: "lerna/3.22.1/node@v16.20.0+x64 (darwin)",
			want:       "16.20.0",
		},
		{
			name:        "exact version match",
			nodeVersion: "16.13.0",
			want:        "16.13.0",
		},
		{
			name:        "trust the future",
			nodeVersion: "99.0.0",
			want:        "99.0.0",
		},
		{
			name:        "node 8 upgrades to default",
			nodeVersion: "8.15.0",
			want:        "8.16.2",
		},
		{
			name:        "node 9 upgrades to 10",
			nodeVersion: "9.0.0",
			want:        "10.16.3",
		},
		{
			name:        "invalid semver returns error",
			nodeVersion: "not.a.version",
			want:        "",
			wantErr:     true,
		},
		{
			name:        "very old version falls back to appropriate default",
			nodeVersion: "6.0.0",
			want:        "8.16.2",
		},
		{
			name:        "handles non-MUSL versions correctly",
			nodeVersion: "13.10.0", // Exists but no MUSL
			want:        "13.10.1", // Exists and has MUSL
		},
		{
			name:        "non-existent defaults to highest patch version of next highest release",
			nodeVersion: "14.14.1",
			want:        "14.15.5",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := PickNodeRelease(&reg.NPMVersion{NPMVersion: tt.npmVersion, NodeVersion: tt.nodeVersion}, tt.published)
			if (err != nil) != tt.wantErr {
				t.Errorf("PickNodeRelease() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr {
				return
			}
			if diff := cmp.Diff(tt.want, got.Version.String()); diff != "" {
				t.Errorf("PickNodeRelease() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestPickNPMVersion(t *testing.T) {
	published := must(time.Parse(time.DateOnly, "2023-10-07"))
	tests := []struct {
		name        string
		npmVersion  string
		nodeVersion string
		published   time.Time
		want        string
		wantErr     bool
	}{
		{
			name:       "prerelease version maps to its release",
			npmVersion: "6.0.0-beta.1",
			want:       "6.0.0",
		},
		{
			name:       "next prerelease maps to its release",
			npmVersion: "6.12.0-next.0",
			want:       "6.12.0",
		},
		{
			name:       "unpublished 6.9.1 upgrades to 6.9.2",
			npmVersion: "6.9.1-next.0",
			want:       "6.9.2",
		},
		{
			name:       "canary prerelease applies the npm 5 upgrade",
			npmVersion: "5.5.1-canary.5",
			want:       "5.6.0",
		},
		{
			name:       "prerelease below 5.x upgrades to 5.0.4",
			npmVersion: "1.1.0-beta-4",
			want:       "5.0.4",
		},
		{
			name:       "user agent without a node uses the publish time",
			npmVersion: "ethers-dist@0.0.1",
			published:  published,
			want:       "10.1.0",
		},
		{
			name:       "lerna user agent uses the npm bundled with its node",
			npmVersion: "lerna/3.22.1/node@v16.20.0+x64 (darwin)",
			want:       "8.19.4",
		},
		{
			name:        "lerna user agent takes precedence over the node version field",
			npmVersion:  "lerna/4.11.5/node@v26.8.1+arm64 (darwin)",
			nodeVersion: "12.22.12",
			want:        "11.19.0",
		},
		{
			name:        "missing npm version uses the npm bundled with its node",
			nodeVersion: "18.5.0",
			want:        "8.12.1",
		},
		{
			name:        "missing npm version with node above the table uses the newest npm",
			nodeVersion: "99.0.0",
			want:        reg.UnofficialNodeReleases[0].NPM.String(),
		},
		{
			name:        "missing npm version with invalid node version returns error",
			nodeVersion: "not.a.version",
			published:   published,
			wantErr:     true,
		},
		{
			name:      "missing npm and node versions use the publish time",
			published: must(time.Parse(time.DateOnly, "2020-11-01")),
			want:      "6.14.8",
		},
		{
			name:      "publish time before the table uses the earliest release",
			published: must(time.Parse(time.DateOnly, "2018-07-29")),
			want:      "6.9.0",
		},
		{
			name:       "build tag version returns error",
			npmVersion: "6.0.0+20200101",
			wantErr:    true,
		},
		{
			name:       "less than version 5.x upgrades to 5.0.4",
			npmVersion: "4.2.0",
			want:       "5.0.4",
		},
		{
			name:       "version 5.4.x upgrades to 5.6.0",
			npmVersion: "5.4.2",
			want:       "5.6.0",
		},
		{
			name:       "version 5.5.x upgrades to 5.6.0",
			npmVersion: "5.5.1",
			want:       "5.6.0",
		},
		{
			name:       "version 5.3.x stays as is",
			npmVersion: "5.3.0",
			want:       "5.3.0",
		},
		{
			name:       "version 5.6.x stays as is",
			npmVersion: "5.6.0",
			want:       "5.6.0",
		},
		{
			name:       "version 6.x stays as is",
			npmVersion: "6.14.8",
			want:       "6.14.8",
		},
		{
			name:       "version 7.x stays as is",
			npmVersion: "7.0.0",
			want:       "7.0.0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := PickNPMVersion(&reg.NPMVersion{NPMVersion: tt.npmVersion, NodeVersion: tt.nodeVersion}, tt.published)
			if (err != nil) != tt.wantErr {
				t.Errorf("PickNPMVersion() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr {
				return
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("PickNPMVersion() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestInferStrategy_NPM(t *testing.T) {
	for _, tc := range []struct {
		name            string
		pkg             string
		version         string
		repoYAML        string
		versionMetadata string
		packageMetadata string
		locationHint    *rebuild.LocationHint
		wantCommitID    string
		wantStrategyFn  func(commitID string) rebuild.Strategy
		wantErr         bool
		wantLocated     bool   // the error carries the resolved location
		wantNoRef       string // commit a NO_REF error is located at
		searchHistory   bool   // leave RefMap unset, so InferStrategy searches the package.json history
	}{
		{
			name:    "NPMPackBuild - ref from gitHead",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial-commit
    files:
      package.json: |
        {"name": "test-package", "version": "0.9.0"}
  - id: version-bump
    parent: initial-commit
    files:
      package.json: |
        {"name": "test-package", "version": "1.0.0"}
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","_npmVersion":"8.1.2","dist":{"tarball":"url1"},"gitHead":"INSERT_COMMIT_ID"}`,
			packageMetadata: `{"name":"test-package","time":{"1.0.0":"2023-01-01T12:00:00.000Z"}}`,
			wantCommitID:    "version-bump",
			wantStrategyFn: func(commitID string) rebuild.Strategy {
				return &NPMPackBuild{
					Location: rebuild.Location{
						Repo: "https://github.com/test-org/test-package",
						Ref:  commitID,
						Dir:  "",
					},
					NPMVersion: "8.1.2",
				}
			},
		},
		{
			name:    "NPMPackBuild - npm version from publish time",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial-commit
  - id: version-bump
    parent: initial-commit
    files:
      package.json: |
        {"name": "test-package", "version": "1.0.0"}
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","dist":{"tarball":"url1"},"gitHead":"INSERT_COMMIT_ID"}`, // No _npmVersion
			packageMetadata: `{"name":"test-package","time":{"1.0.0":"2023-10-07T12:00:00.000Z"}}`,
			wantCommitID:    "version-bump",
			wantStrategyFn: func(commitID string) rebuild.Strategy {
				return &NPMPackBuild{
					Location: rebuild.Location{
						Repo: "https://github.com/test-org/test-package",
						Ref:  commitID,
						Dir:  "",
					},
					NPMVersion: "10.1.0",
				}
			},
		},
		{
			name:    "NPMPackBuild - ref from tag",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial-commit
  - id: tagged-commit
    parent: initial-commit
    tag: v1.0.0
    files:
      package.json: |
        {"name": "test-package", "version": "1.0.0"}
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","_npmVersion":"7.5.0","dist":{"tarball":"url2"}}`, // No gitHead
			packageMetadata: `{"name":"test-package","time":{"1.0.0":"2023-01-01T12:00:00.000Z"}}`,
			wantCommitID:    "tagged-commit",
			wantStrategyFn: func(commitID string) rebuild.Strategy {
				return &NPMPackBuild{
					Location: rebuild.Location{
						Repo: "https://github.com/test-org/test-package",
						Ref:  commitID,
						Dir:  "",
					},
					NPMVersion: "7.5.0",
				}
			},
		},
		{
			name:    "NPMPackBuild - ref from refmap",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial-commit
  - id: version-bump
    parent: initial-commit
    files:
      package.json: |
        {"name": "test-package", "version": "1.0.0"}
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","_npmVersion":"6.14.0","dist":{"tarball":"url3"}}`, // No gitHead, no relevant tag in YAML
			packageMetadata: `{"name":"test-package","time":{"1.0.0":"2023-01-01T12:00:00.000Z"}}`,
			wantCommitID:    "version-bump",
			wantStrategyFn: func(commitID string) rebuild.Strategy {
				return &NPMPackBuild{
					Location: rebuild.Location{
						Repo: "https://github.com/test-org/test-package",
						Ref:  commitID,
						Dir:  "",
					},
					NPMVersion: "6.14.0",
				}
			},
		},
		{
			name:    "NPMCustomBuild - from build script",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial-commit
  - id: version-bump
    parent: initial-commit
    files:
      package.json: |
        {"name": "test-package", "version": "1.0.0", "scripts": {"build": "tsc"}}
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","_npmVersion":"8.2.0","dist":{"tarball":"url4"},"gitHead":"INSERT_COMMIT_ID"}`,
			packageMetadata: `{"name":"test-package","time":{"1.0.0":"2023-02-10T10:00:00.000Z"}}`,
			wantCommitID:    "version-bump",
			wantStrategyFn: func(commitID string) rebuild.Strategy {
				return &NPMCustomBuild{
					Location: rebuild.Location{
						Repo: "https://github.com/test-org/test-package",
						Ref:  commitID,
						Dir:  "",
					},
					NPMVersion:        "8.2.0",
					NodeVersion:       "18.14.0",
					Command:           "build",
					RegistryTime:      must(time.Parse(time.RFC3339, "2023-02-10T10:00:00.000Z")),
					PrepackRemoveDeps: true,
				}
			},
		},
		{
			name:    "NPMCustomBuild - rely on implicit prepare script",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial-commit
  - id: version-bump
    parent: initial-commit
    files:
      package.json: |
        {"name": "test-package", "version": "1.0.0", "scripts": {"prepare": "npm run compile"}}
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","_npmVersion":"9.0.0","dist":{"tarball":"url5"},"gitHead":"INSERT_COMMIT_ID"}`,
			packageMetadata: `{"name":"test-package","time":{"1.0.0":"2023-03-01T11:00:00.000Z"}}`,
			wantCommitID:    "version-bump",
			wantStrategyFn: func(commitID string) rebuild.Strategy {
				return &NPMCustomBuild{
					Location: rebuild.Location{
						Repo: "https://github.com/test-org/test-package",
						Ref:  commitID,
						Dir:  "",
					},
					NPMVersion:   "9.0.0",
					NodeVersion:  "18.14.2",
					RegistryTime: must(time.Parse(time.RFC3339, "2023-03-01T11:00:00.000Z")),
				}
			},
		},
		{
			name:    "NPMCustomBuild - from build script",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial-commit
  - id: version-bump
    parent: initial-commit
    files:
      package.json: |
        {"name": "test-package", "version": "1.0.0", "scripts": {"build": "tsc"}}
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","_npmVersion":"6.2.0","dist":{"tarball":"url4"},"gitHead":"INSERT_COMMIT_ID"}`,
			packageMetadata: `{"name":"test-package","time":{"1.0.0":"2023-02-10T10:00:00.000Z"}}`,
			wantCommitID:    "version-bump",
			wantStrategyFn: func(commitID string) rebuild.Strategy {
				return &NPMCustomBuild{
					Location: rebuild.Location{
						Repo: "https://github.com/test-org/test-package",
						Ref:  commitID,
						Dir:  "",
					},
					NPMVersion:        "6.2.0",
					NodeVersion:       "18.14.0",
					Command:           "build",
					RegistryTime:      must(time.Parse(time.RFC3339, "2023-02-10T10:00:00.000Z")),
					PrepackRemoveDeps: true,
					KeepRoot:          true,
				}
			},
		},
		{
			name:    "Error - unreadable package.json in commit",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial-commit
  - id: version-bump
    parent: initial-commit
    files:
      package.json: "this is not json" # Invalid package.json in the repo commit
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","_npmVersion":"8.0.0","dist":{"tarball":"url6"},"gitHead":"INSERT_COMMIT_ID"}`,
			packageMetadata: `{"name":"test-package","time":{"1.0.0":"2023-01-01T12:00:00.000Z"}}`,
			wantErr:         true,
			wantNoRef:       "version-bump",
		},
		{
			name:    "Error - missing upload time for custom build",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: version-bump
    files:
      package.json: |
        {"name": "test-package", "version": "1.0.0", "scripts": {"build": "echo build"}}
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","_npmVersion":"8.0.0","dist":{"tarball":"url7"},"gitHead":"INSERT_COMMIT_ID"}`,
			packageMetadata: `{"name":"test-package","time":{}}`, // Missing time for "1.0.0"
			wantErr:         true,
		},
		{
			name:    "Hint usage - NPMPackBuild",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial-commit
  - id: version-bump
    parent: initial-commit
    files:
      pkg/package.json: |
        {"name": "test-package", "version": "1.0.0"}
  - id: other-commit
    parent: initial-commit
    tag: v1.0.0
    files:
      package.json: |
        {"name": "test-package", "version": "1.0.0"}
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","_npmVersion":"8.1.2","dist":{"tarball":"url1"}}`,
			packageMetadata: `{"name":"test-package","time":{"1.0.0":"2023-01-01T12:00:00.000Z"}}`,
			locationHint: &rebuild.LocationHint{
				Location: rebuild.Location{
					Repo: "https://github.com/test-org/test-package",
					Ref:  "INSERT_COMMIT_ID",
				},
			},
			wantCommitID: "version-bump",
			wantStrategyFn: func(commitID string) rebuild.Strategy {
				return &NPMPackBuild{
					Location: rebuild.Location{
						Repo: "https://github.com/test-org/test-package",
						Ref:  commitID,
						Dir:  "",
					},
					NPMVersion: "8.1.2",
				}
			},
		},
		{
			name:    "located error when the node version is unusable",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial-commit
  - id: version-bump
    parent: initial-commit
    files:
      package.json: |
        {"name": "test-package", "version": "1.0.0", "scripts": {"build": "tsc"}}
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","_npmVersion":"8.2.0","_nodeVersion":"bogus","dist":{"tarball":"url6"},"gitHead":"INSERT_COMMIT_ID"}`,
			packageMetadata: `{"name":"test-package","time":{"1.0.0":"2023-01-01T12:00:00.000Z"}}`,
			wantCommitID:    "version-bump",
			wantErr:         true,
			wantLocated:     true,
		},
		{
			name:    "located error when the npm version is unusable",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: initial-commit
  - id: version-bump
    parent: initial-commit
    files:
      package.json: |
        {"name": "test-package", "version": "1.0.0"}
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","_nodeVersion":"bogus","dist":{"tarball":"url6"},"gitHead":"INSERT_COMMIT_ID"}`, // No _npmVersion
			packageMetadata: `{"name":"test-package","time":{"1.0.0":"2023-01-01T12:00:00.000Z"}}`,
			wantCommitID:    "version-bump",
			wantErr:         true,
			wantLocated:     true,
		},
		{
			name:    "package.json search finds a declaration shortly before the publish time",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: stale-declaration
    time: 2020-01-01T00:00:00Z
    files:
      package.json: |
        {"name": "test-package", "version": "1.0.0"}
  - id: before-publish
    parent: stale-declaration
    time: 2023-05-01T00:00:00Z
    files:
      README.md: "docs\n"
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","_npmVersion":"8.1.2","dist":{"tarball":"url7"}}`,
			packageMetadata: `{"name":"test-package","time":{"1.0.0":"2020-02-01T00:00:00.000Z"}}`,
			searchHistory:   true,
			wantCommitID:    "stale-declaration",
			wantStrategyFn: func(commitID string) rebuild.Strategy {
				return &NPMPackBuild{
					Location:   rebuild.Location{Repo: "https://github.com/test-org/test-package", Ref: commitID},
					NPMVersion: "8.1.2",
				}
			},
		},
		{
			name:    "package.json search leaves out a declaration long before the publish time",
			pkg:     "test-package",
			version: "1.0.0",
			repoYAML: `commits:
  - id: stale-declaration
    time: 2020-01-01T00:00:00Z
    files:
      package.json: |
        {"name": "test-package", "version": "1.0.0"}
  - id: before-publish
    parent: stale-declaration
    time: 2023-05-01T00:00:00Z
    files:
      README.md: "docs\n"
`,
			versionMetadata: `{"name":"test-package","version":"1.0.0","_npmVersion":"8.1.2","dist":{"tarball":"url8"}}`,
			packageMetadata: `{"name":"test-package","time":{"1.0.0":"2023-06-01T00:00:00.000Z"}}`,
			searchHistory:   true,
			wantErr:         true,
			wantNoRef:       "before-publish",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			repo := must(gitxtest.CreateRepoFromYAML(tc.repoYAML, nil))
			targetCommitID := repo.Commits[tc.wantCommitID].String()
			tc.versionMetadata = strings.ReplaceAll(tc.versionMetadata, "INSERT_COMMIT_ID", targetCommitID)
			if tc.locationHint != nil {
				tc.locationHint.Location.Ref = strings.ReplaceAll(tc.locationHint.Location.Ref, "INSERT_COMMIT_ID", targetCommitID)
			}
			target := rebuild.Target{
				Ecosystem: rebuild.NPM,
				Package:   tc.pkg,
				Version:   tc.version,
			}
			target.Artifact = ArtifactName(target)
			client := httpxtest.MockClient{
				Calls: []httpxtest.Call{
					{
						URL: "https://registry.npmjs.org/" + tc.pkg + "/" + tc.version,
						Response: &http.Response{
							StatusCode: 200,
							Body:       httpxtest.Body(tc.versionMetadata),
						},
					},
				},
				URLValidator: httpxtest.NewURLValidator(t),
			}
			if tc.packageMetadata != "" {
				client.Calls = append(client.Calls, httpxtest.Call{
					URL: "https://registry.npmjs.org/" + tc.pkg,
					Response: &http.Response{
						StatusCode: 200,
						Body:       httpxtest.Body(tc.packageMetadata),
					},
				})
			}
			mux := rebuild.RegistryMux{NPM: &reg.HTTPRegistry{Client: &client}}
			rcfg := &rebuild.RepoConfig{
				Repo: gitx.Repo{Repository: repo.Repository, Storer: repo.Storer},
				URI:  "https://github.com/test-org/test-package",
			}
			if !tc.searchHistory {
				rcfg.RefMap = map[string]string{"1.0.0": repo.Commits["version-bump"].String()}
			}
			s, err := Rebuilder{}.InferStrategy(ctx, target, mux, rcfg, tc.locationHint)
			if tc.wantErr {
				if err == nil {
					t.Errorf("InferStrategy expected error, got %v", s)
				}
				var located *rebuild.InferenceError
				wantLocated := tc.wantLocated || tc.wantNoRef != ""
				if errors.As(err, &located) != wantLocated {
					t.Errorf("located error = %v, want %v: %v", !wantLocated, wantLocated, err)
				} else if tc.wantNoRef != "" {
					if want := repo.Commits[tc.wantNoRef].String(); located.Detail.Kind != rebuild.FailureNoRef || located.Detail.Location.Ref != want {
						t.Errorf("kind %q at %q, want %q at %q", located.Detail.Kind, located.Detail.Location.Ref, rebuild.FailureNoRef, want)
					}
				} else if tc.wantLocated && (located.Detail.Kind != "" || located.Detail.Location.Ref != targetCommitID) {
					t.Errorf("located ref = %q (kind %q), want %q", located.Detail.Location.Ref, located.Detail.Kind, targetCommitID)
				}
			} else if err != nil {
				t.Fatalf("InferStrategy failed: %v", err)
			} else {
				if tc.wantStrategyFn == nil {
					t.Fatal("tc.wantFn is nil but no error was expected")
				}
				want := tc.wantStrategyFn(targetCommitID)
				if diff := cmp.Diff(want, s); diff != "" {
					t.Errorf("InferStrategy mismatch (-want +got):\n%s", diff)
				}
			}
		})
	}
}

func TestContainsWorkspace(t *testing.T) {
	tests := []struct {
		name     string
		patterns []string
		rel      string
		want     bool
	}{
		{name: "Exact", patterns: []string{"client-js"}, rel: "client-js", want: true},
		{name: "SingleStar", patterns: []string{"packages/*"}, rel: "packages/a", want: true},
		{name: "LeadingDotSlash", patterns: []string{"./packages/*"}, rel: "packages/a", want: true},
		{name: "LeadingSlash", patterns: []string{"/packages/*"}, rel: "packages/a", want: true},
		{name: "Globstar", patterns: []string{"packages/**"}, rel: "packages/utils/a", want: true},
		{name: "GlobstarStar", patterns: []string{"packages/**/*"}, rel: "packages/a", want: true},
		{name: "Excluded", patterns: []string{"packages/*", "!packages/b"}, rel: "packages/b", want: false},
		{name: "Reincluded", patterns: []string{"packages/**", "!packages/b/**", "packages/b/a"}, rel: "packages/b/a", want: true},
		{name: "UnsupportedPatternIgnored", patterns: []string{"packages/**/*", "!**/dist/**"}, rel: "packages/a", want: true},
		{name: "Empty", rel: "packages/a", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if diff := cmp.Diff(tc.want, containsWorkspace(tc.patterns, tc.rel)); diff != "" {
				t.Errorf("containsWorkspace() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestFindWorkspaceRoot(t *testing.T) {
	tests := []struct {
		name     string
		repoYAML string
		pkgDir   string
		want     string
	}{
		{
			name: "RootPackage",
			repoYAML: `commits:
  - id: c1
    files:
      package.json: |
        {"workspaces": ["packages/*"]}
`,
			pkgDir: "",
			want:   "",
		},
		{
			name: "WorkspacesArray",
			repoYAML: `commits:
  - id: c1
    files:
      package.json: |
        {"workspaces": ["packages/*"]}
      packages/a/package.json: |
        {"name": "a"}
`,
			pkgDir: "packages/a",
			want:   ".",
		},
		{
			name: "WorkspacesObject",
			repoYAML: `commits:
  - id: c1
    files:
      package.json: |
        {"workspaces": {"packages": ["packages/*"]}}
      packages/a/package.json: |
        {"name": "a"}
`,
			pkgDir: "packages/a",
			want:   ".",
		},
		{
			name: "NestedWorkspace",
			repoYAML: `commits:
  - id: c1
    files:
      js/package.json: |
        {"workspaces": ["packages/*"]}
      js/packages/a/package.json: |
        {"name": "a"}
`,
			pkgDir: "js/packages/a",
			want:   "js",
		},
		{
			name: "UnlistedSubdir",
			repoYAML: `commits:
  - id: c1
    files:
      package.json: |
        {"workspaces": ["packages/*"]}
      tools/a/package.json: |
        {"name": "a"}
`,
			pkgDir: "tools/a",
			want:   "",
		},
		{
			name: "InvalidPath",
			repoYAML: `commits:
  - id: c1
    files:
      package.json: |
        {"workspaces": ["packages/*"]}
`,
			pkgDir: "../packages/a",
			want:   "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := must(gitxtest.CreateRepoFromYAML(tc.repoYAML, nil))
			c := must(repo.Repository.CommitObject(git2.NewHash(repo.Commits["c1"].String())))
			tree := must(c.Tree())
			if diff := cmp.Diff(tc.want, findWorkspaceRoot(tree, tc.pkgDir)); diff != "" {
				t.Errorf("findWorkspaceRoot() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestParsePNPMVersion(t *testing.T) {
	tests := []struct {
		name string
		pm   reg.PackageManager
		want string
	}{
		{name: "Exact", pm: "pnpm@10.23.0", want: "10.23.0"},
		{name: "WithHash", pm: "pnpm@10.23.0+sha512.deadbeef", want: "10.23.0"},
		{name: "RangeRejected", pm: "pnpm@^10.0.0", want: ""},
		{name: "OtherPM", pm: "yarn@4.12.0", want: ""},
		{name: "NonString", pm: `{"name":"pnpm"}`, want: ""},
		{name: "Empty", pm: "", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if diff := cmp.Diff(tc.want, parsePNPMVersion(tc.pm)); diff != "" {
				t.Errorf("parsePNPMVersion() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestPickPNPMPackTool(t *testing.T) {
	tests := []struct {
		name       string
		pkg        reg.PackageJSON
		pub        reg.NPMVersion
		needsBuild bool
		want       string
	}{
		{name: "BuildDefaultsToPNPM", pub: reg.NPMVersion{NPMVersion: "11.0.0"}, needsBuild: true, want: "pnpm"},
		{name: "KeptPackageManagerUsesNPM", pkg: reg.PackageJSON{PackageManager: "pnpm@10.0.0"}, pub: reg.NPMVersion{NPMVersion: "11.0.0", PackageManager: "pnpm@10.0.0"}, needsBuild: true, want: ""},
		{name: "KeptStrippedScriptUsesNPM", pkg: reg.PackageJSON{Scripts: reg.Scripts{"prepack": "echo"}}, pub: reg.NPMVersion{NPMVersion: "11.0.0", Scripts: reg.Scripts{"prepack": "echo"}}, needsBuild: true, want: ""},
		{name: "PackOnlyStrippedPackageManager", pkg: reg.PackageJSON{PackageManager: "pnpm@10.0.0"}, pub: reg.NPMVersion{NPMVersion: "11.0.0"}, want: "pnpm"},
		{name: "PackOnlyMissingNPMVersion", want: "pnpm"},
		{name: "PackOnlyUnchangedUsesNPM", pub: reg.NPMVersion{NPMVersion: "11.0.0"}, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if diff := cmp.Diff(tc.want, pickPNPMPackTool(tc.pkg, &tc.pub, tc.needsBuild)); diff != "" {
				t.Errorf("pickPNPMPackTool() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestInferBuildPNPM(t *testing.T) {
	ut := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		repoYAML string
		dir      string
		vmeta    reg.NPMVersion
		want     func(ref string) rebuild.Strategy
	}{
		{
			name: "PinnedWorkspaceBuild",
			repoYAML: `commits:
  - id: c1
    files:
      package.json: |
        {"packageManager": "pnpm@10.23.0"}
      pnpm-workspace.yaml: |
        packages:
          - packages/*
      pnpm-lock.yaml: |
        lockfileVersion: '9.0'
      packages/a/package.json: |
        {"name": "a", "version": "1.0.0", "scripts": {"build": "tsc"}}
`,
			dir:   "packages/a",
			vmeta: reg.NPMVersion{NPMVersion: "11.0.0", NodeVersion: "22.12.0"},
			want: func(ref string) rebuild.Strategy {
				return &NPMCustomBuild{
					Location:      rebuild.Location{Repo: "https://github.com/org/repo", Ref: ref, Dir: "packages/a"},
					NPMVersion:    "11.0.0",
					NodeVersion:   "22.12.0",
					Command:       "build",
					RegistryTime:  ut,
					WorkspaceRoot: ".",
					PNPMVersion:   "10.23.0",
					PackTool:      "pnpm",
				}
			},
		},
		{
			name: "NestedPinnedWorkspace",
			repoYAML: `commits:
  - id: c1
    files:
      js/package.json: |
        {"packageManager": "pnpm@10.29.3"}
      js/pnpm-workspace.yaml: |
        packages:
          - packages/**
      js/pnpm-lock.yaml: |
        lockfileVersion: '9.0'
      js/packages/sub/a/package.json: |
        {"name": "a", "version": "1.0.0", "scripts": {"build": "tsc"}}
`,
			dir:   "js/packages/sub/a",
			vmeta: reg.NPMVersion{NPMVersion: "11.0.0", NodeVersion: "22.12.0"},
			want: func(ref string) rebuild.Strategy {
				return &NPMCustomBuild{
					Location:      rebuild.Location{Repo: "https://github.com/org/repo", Ref: ref, Dir: "js/packages/sub/a"},
					NPMVersion:    "11.0.0",
					NodeVersion:   "22.12.0",
					Command:       "build",
					RegistryTime:  ut,
					WorkspaceRoot: "js",
					PNPMVersion:   "10.29.3",
					PackTool:      "pnpm",
				}
			},
		},
		{
			name: "UnpinnedWorkspaceStaysLocalNPM",
			repoYAML: `commits:
  - id: c1
    files:
      package.json: |
        {"private": true}
      pnpm-workspace.yaml: |
        packages:
          - packages/*
      pnpm-lock.yaml: |
        lockfileVersion: '9.0'
      packages/a/package.json: |
        {"name": "a", "version": "1.0.0", "scripts": {"build": "tsc"}}
`,
			dir:   "packages/a",
			vmeta: reg.NPMVersion{NPMVersion: "11.0.0", NodeVersion: "22.12.0"},
			want: func(ref string) rebuild.Strategy {
				return &NPMCustomBuild{
					Location:          rebuild.Location{Repo: "https://github.com/org/repo", Ref: ref, Dir: "packages/a"},
					NPMVersion:        "11.0.0",
					NodeVersion:       "22.12.0",
					Command:           "build",
					RegistryTime:      ut,
					PrepackRemoveDeps: true,
				}
			},
		},
		{
			name: "SettingsOnlyWorkspaceIgnored",
			repoYAML: `commits:
  - id: c1
    files:
      package.json: |
        {"packageManager": "pnpm@10.23.0"}
      pnpm-workspace.yaml: |
        minimumReleaseAge: 2880
      pnpm-lock.yaml: |
        lockfileVersion: '9.0'
      packages/a/package.json: |
        {"name": "a", "version": "1.0.0", "scripts": {"build": "tsc"}}
`,
			dir:   "packages/a",
			vmeta: reg.NPMVersion{NPMVersion: "11.0.0", NodeVersion: "22.12.0"},
			want: func(ref string) rebuild.Strategy {
				return &NPMCustomBuild{
					Location:          rebuild.Location{Repo: "https://github.com/org/repo", Ref: ref, Dir: "packages/a"},
					NPMVersion:        "11.0.0",
					NodeVersion:       "22.12.0",
					Command:           "build",
					RegistryTime:      ut,
					PrepackRemoveDeps: true,
				}
			},
		},
		{
			name: "MissingLockfileStaysNPM",
			repoYAML: `commits:
  - id: c1
    files:
      package.json: |
        {"name": "a", "version": "1.0.0", "packageManager": "pnpm@10.23.0", "scripts": {"build": "tsc"}}
`,
			vmeta: reg.NPMVersion{NPMVersion: "11.0.0", NodeVersion: "22.12.0"},
			want: func(ref string) rebuild.Strategy {
				return &NPMCustomBuild{
					Location:          rebuild.Location{Repo: "https://github.com/org/repo", Ref: ref},
					NPMVersion:        "11.0.0",
					NodeVersion:       "22.12.0",
					Command:           "build",
					RegistryTime:      ut,
					PrepackRemoveDeps: true,
				}
			},
		},
		{
			name: "PackOnlyStrippedPackageManager",
			repoYAML: `commits:
  - id: c1
    files:
      package.json: |
        {"name": "a", "version": "1.0.0", "packageManager": "pnpm@12.23.0"}
      pnpm-lock.yaml: |
        lockfileVersion: '9.0'
`,
			vmeta: reg.NPMVersion{NPMVersion: "11.0.0", NodeVersion: "22.12.0"},
			want: func(ref string) rebuild.Strategy {
				return &NPMCustomBuild{
					Location:     rebuild.Location{Repo: "https://github.com/org/repo", Ref: ref},
					NPMVersion:   "11.0.0",
					NodeVersion:  "22.12.0",
					RegistryTime: ut,
					PNPMVersion:  "12.23.0",
					PackTool:     "pnpm",
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := must(gitxtest.CreateRepoFromYAML(tc.repoYAML, nil))
			ref := repo.Commits["c1"].String()
			rcfg := &rebuild.RepoConfig{Repo: gitx.Repo{Repository: repo.Repository, Storer: repo.Storer}, URI: "https://github.com/org/repo"}
			got, err := inferBuild(rcfg, &tc.vmeta, rebuild.Location{Repo: rcfg.URI, Ref: ref, Dir: tc.dir}, "", ut)
			if err != nil {
				t.Fatalf("inferBuild() unexpected error: %v", err)
			}
			if diff := cmp.Diff(tc.want(ref), got); diff != "" {
				t.Errorf("inferBuild() mismatch (-want +got):\n%s", diff)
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

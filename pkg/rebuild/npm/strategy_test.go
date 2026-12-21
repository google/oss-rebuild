// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package npm

import (
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"gopkg.in/yaml.v3"
)

func TestNPMStrategies(t *testing.T) {
	defaultLocation := rebuild.Location{
		Dir:  "the_dir",
		Ref:  "the_ref",
		Repo: "the_repo",
	}
	tests := []struct {
		name     string
		strategy rebuild.Strategy
		want     rebuild.Instructions
	}{
		{
			"PackBuildVersionOverride",
			&NPMPackBuild{
				Location:        defaultLocation,
				NPMVersion:      "red",
				VersionOverride: "green",
			},
			rebuild.Instructions{
				Location: defaultLocation,
				Requires: rebuild.RequiredEnv{
					SystemDeps: []string{"git", "npm"},
				},
				Source: "git checkout --force 'the_ref'",
				Deps:   "",
				Build: `PATH=/usr/bin:/bin:/usr/local/bin npm version --ignore-scripts --prefix the_dir --no-git-tag-version green
/usr/bin/npx --package=npm@red -c 'cd the_dir && npm pack'`,
				OutputPath: "the_dir/the_artifact",
			},
		},
		{
			"PackBuildNoVersionOverride",
			&NPMPackBuild{
				Location:        defaultLocation,
				NPMVersion:      "red",
				VersionOverride: "",
			},
			rebuild.Instructions{
				Location: defaultLocation,
				Requires: rebuild.RequiredEnv{
					SystemDeps: []string{"git", "npm"},
				},
				Source:     "git checkout --force 'the_ref'",
				Deps:       "",
				Build:      `/usr/bin/npx --package=npm@red -c 'cd the_dir && npm pack'`,
				OutputPath: "the_dir/the_artifact",
			},
		},
		{
			"PackBuildNoDir",
			&NPMPackBuild{
				Location: rebuild.Location{
					Dir:  ".",
					Ref:  "the_ref",
					Repo: "the_repo",
				},
				NPMVersion:      "red",
				VersionOverride: "",
			},
			rebuild.Instructions{
				Location: rebuild.Location{
					Dir:  ".",
					Ref:  "the_ref",
					Repo: "the_repo",
				},
				Requires: rebuild.RequiredEnv{
					SystemDeps: []string{"git", "npm"},
				},
				Source:     "git checkout --force 'the_ref'",
				Deps:       "",
				Build:      `/usr/bin/npx --package=npm@red -c 'npm pack'`,
				OutputPath: "the_artifact",
			},
		},
		{
			"CustomBuildVersionOverride",
			&NPMCustomBuild{
				Location:          defaultLocation,
				NPMVersion:        "red",
				NodeVersion:       "blue",
				VersionOverride:   "green",
				Command:           "yellow",
				RegistryTime:      time.Date(2006, time.January, 2, 3, 4, 5, 0, time.UTC),
				PrepackRemoveDeps: true,
			},
			rebuild.Instructions{
				Location: defaultLocation,
				Requires: rebuild.RequiredEnv{
					SystemDeps: []string{"git", "npm"},
				},
				Source: "git checkout --force 'the_ref'",
				Deps: `wget -O - https://unofficial-builds.nodejs.org/download/release/vblue/node-vblue-linux-x64-musl.tar.gz | tar xzf - --strip-components=1 -C /usr/local/
/usr/local/bin/npx --package=npm@red -c 'cd the_dir && npm_config_registry=http://npm:2006-01-02T03:04:05Z@orange npm install --force --no-audit'`,
				Build: `PATH=/usr/bin:/bin:/usr/local/bin npm version --ignore-scripts --prefix the_dir --no-git-tag-version green
/usr/local/bin/npx --package=npm@red -c 'cd the_dir && npm run yellow && rm -rf node_modules && npm pack'`,
				OutputPath: "the_dir/the_artifact",
			},
		},
		{
			"CustomBuildNoVersionOverride",
			&NPMCustomBuild{
				Location:          defaultLocation,
				NPMVersion:        "red",
				NodeVersion:       "blue",
				VersionOverride:   "",
				Command:           "yellow",
				RegistryTime:      time.Date(2006, time.January, 2, 3, 4, 5, 0, time.UTC),
				PrepackRemoveDeps: true,
			},
			rebuild.Instructions{
				Location: defaultLocation,
				Requires: rebuild.RequiredEnv{
					SystemDeps: []string{"git", "npm"},
				},
				Source: "git checkout --force 'the_ref'",
				Deps: `wget -O - https://unofficial-builds.nodejs.org/download/release/vblue/node-vblue-linux-x64-musl.tar.gz | tar xzf - --strip-components=1 -C /usr/local/
/usr/local/bin/npx --package=npm@red -c 'cd the_dir && npm_config_registry=http://npm:2006-01-02T03:04:05Z@orange npm install --force --no-audit'`,
				Build:      `/usr/local/bin/npx --package=npm@red -c 'cd the_dir && npm run yellow && rm -rf node_modules && npm pack'`,
				OutputPath: "the_dir/the_artifact",
			},
		},
		{
			"CustomBuildNoRegistryTime",
			&NPMCustomBuild{
				Location:          defaultLocation,
				NPMVersion:        "red",
				NodeVersion:       "blue",
				VersionOverride:   "",
				Command:           "yellow",
				PrepackRemoveDeps: true,
			},
			rebuild.Instructions{
				Location: defaultLocation,
				Requires: rebuild.RequiredEnv{
					SystemDeps: []string{"git", "npm"},
				},
				Source: "git checkout --force 'the_ref'",
				Deps: `wget -O - https://unofficial-builds.nodejs.org/download/release/vblue/node-vblue-linux-x64-musl.tar.gz | tar xzf - --strip-components=1 -C /usr/local/
/usr/local/bin/npx --package=npm@red -c 'cd the_dir && npm install --force --no-audit'`,
				Build:      `/usr/local/bin/npx --package=npm@red -c 'cd the_dir && npm run yellow && rm -rf node_modules && npm pack'`,
				OutputPath: "the_dir/the_artifact",
			},
		},
		{
			"CustomBuildNoDir",
			&NPMCustomBuild{
				Location: rebuild.Location{
					Dir:  ".",
					Ref:  "the_ref",
					Repo: "the_repo",
				},
				NPMVersion:        "red",
				NodeVersion:       "blue",
				VersionOverride:   "",
				Command:           "yellow",
				RegistryTime:      time.Date(2006, time.January, 2, 3, 4, 5, 0, time.UTC),
				PrepackRemoveDeps: true,
			},
			rebuild.Instructions{
				Location: rebuild.Location{
					Dir:  ".",
					Ref:  "the_ref",
					Repo: "the_repo",
				},
				Requires: rebuild.RequiredEnv{
					SystemDeps: []string{"git", "npm"},
				},
				Source: "git checkout --force 'the_ref'",
				Deps: `wget -O - https://unofficial-builds.nodejs.org/download/release/vblue/node-vblue-linux-x64-musl.tar.gz | tar xzf - --strip-components=1 -C /usr/local/
/usr/local/bin/npx --package=npm@red -c 'npm_config_registry=http://npm:2006-01-02T03:04:05Z@orange npm install --force --no-audit'`,
				Build:      `/usr/local/bin/npx --package=npm@red -c 'npm run yellow && rm -rf node_modules && npm pack'`,
				OutputPath: "the_artifact",
			},
		},
		{
			"CustomBuildNoCommand",
			&NPMCustomBuild{
				Location:     defaultLocation,
				NPMVersion:   "red",
				NodeVersion:  "blue",
				Command:      "",
				RegistryTime: time.Date(2006, time.January, 2, 3, 4, 5, 0, time.UTC),
			},
			rebuild.Instructions{
				Location: defaultLocation,
				Requires: rebuild.RequiredEnv{
					SystemDeps: []string{"git", "npm"},
				},
				Source: "git checkout --force 'the_ref'",
				Deps: `wget -O - https://unofficial-builds.nodejs.org/download/release/vblue/node-vblue-linux-x64-musl.tar.gz | tar xzf - --strip-components=1 -C /usr/local/
/usr/local/bin/npx --package=npm@red -c 'cd the_dir && npm_config_registry=http://npm:2006-01-02T03:04:05Z@orange npm install --force --no-audit'`,
				Build:      `/usr/local/bin/npx --package=npm@red -c 'cd the_dir && npm pack'`,
				OutputPath: "the_dir/the_artifact",
			},
		},
		{
			"CustomBuildKeepRoot",
			&NPMCustomBuild{
				Location: rebuild.Location{
					Dir:  ".",
					Ref:  "the_ref",
					Repo: "the_repo",
				},
				NPMVersion:   "red",
				NodeVersion:  "blue",
				Command:      "yellow",
				RegistryTime: time.Date(2006, time.January, 2, 3, 4, 5, 0, time.UTC),
				KeepRoot:     true,
			},
			rebuild.Instructions{
				Location: rebuild.Location{
					Dir:  ".",
					Ref:  "the_ref",
					Repo: "the_repo",
				},
				Requires: rebuild.RequiredEnv{
					SystemDeps: []string{"git", "npm"},
				},
				Source: "git checkout --force 'the_ref'",
				Deps: `wget -O - https://unofficial-builds.nodejs.org/download/release/vblue/node-vblue-linux-x64-musl.tar.gz | tar xzf - --strip-components=1 -C /usr/local/
/usr/local/bin/npx --package=npm@red -c 'npm_config_registry=http://npm:2006-01-02T03:04:05Z@orange npm install --force --no-audit'`,
				Build:      `/usr/local/bin/npx --package=npm@red -c 'npm config set unsafe-perm true && npm run yellow && npm pack'`,
				OutputPath: "the_artifact",
			},
		},
		{
			"CustomBuildNPM11",
			&NPMCustomBuild{
				Location:     defaultLocation,
				NPMVersion:   "11.3.0",
				NodeVersion:  "blue",
				Command:      "yellow",
				RegistryTime: time.Date(2006, time.January, 2, 3, 4, 5, 0, time.UTC),
			},
			rebuild.Instructions{
				Location: defaultLocation,
				Requires: rebuild.RequiredEnv{
					SystemDeps: []string{"git", "npm"},
				},
				Source: "git checkout --force 'the_ref'",
				Deps: `wget -O - https://unofficial-builds.nodejs.org/download/release/vblue/node-vblue-linux-x64-musl.tar.gz | tar xzf - --strip-components=1 -C /usr/local/
/usr/local/bin/npx --package=npm@11.3.0 -c 'cd the_dir && npm_config_registry=http://npm:2006-01-02T03:04:05Z@orange npm install --force --no-audit --replace-registry-host=never --allow-remote=all'`,
				Build:      `/usr/local/bin/npx --package=npm@11.3.0 -c 'cd the_dir && npm run yellow && npm pack'`,
				OutputPath: "the_dir/the_artifact",
			},
		},
		{
			"CustomBuildNPM11Pre",
			&NPMCustomBuild{
				Location:     defaultLocation,
				NPMVersion:   "11.2.0",
				NodeVersion:  "blue",
				Command:      "yellow",
				RegistryTime: time.Date(2006, time.January, 2, 3, 4, 5, 0, time.UTC),
			},
			rebuild.Instructions{
				Location: defaultLocation,
				Requires: rebuild.RequiredEnv{
					SystemDeps: []string{"git", "npm"},
				},
				Source: "git checkout --force 'the_ref'",
				Deps: `wget -O - https://unofficial-builds.nodejs.org/download/release/vblue/node-vblue-linux-x64-musl.tar.gz | tar xzf - --strip-components=1 -C /usr/local/
/usr/local/bin/npx --package=npm@11.2.0 -c 'cd the_dir && npm_config_registry=http://npm:2006-01-02T03:04:05Z@orange npm install --force --no-audit'`,
				Build:      `/usr/local/bin/npx --package=npm@11.2.0 -c 'cd the_dir && npm run yellow && npm pack'`,
				OutputPath: "the_dir/the_artifact",
			},
		},
		{
			"CustomBuildWorkspaceRoot",
			&NPMCustomBuild{
				Location:      rebuild.Location{Dir: "packages/pkg", Ref: "the_ref", Repo: "the_repo"},
				NPMVersion:    "10.0.0",
				NodeVersion:   "22.0.0",
				Command:       "build",
				WorkspaceRoot: ".",
			},
			rebuild.Instructions{
				Location:   rebuild.Location{Dir: "packages/pkg", Ref: "the_ref", Repo: "the_repo"},
				Requires:   rebuild.RequiredEnv{SystemDeps: []string{"git", "npm"}},
				Source:     "git checkout --force 'the_ref'",
				Deps:       "wget -O - https://unofficial-builds.nodejs.org/download/release/v22.0.0/node-v22.0.0-linux-x64-musl.tar.gz | tar xzf - --strip-components=1 -C /usr/local/\n/usr/local/bin/npx --package=npm@10.0.0 -c 'npm install --force --no-audit'",
				Build:      `/usr/local/bin/npx --package=npm@10.0.0 -c 'cd packages/pkg && npm run build && npm pack'`,
				OutputPath: "packages/pkg/the_artifact",
			},
		},
		{
			"CustomBuildPNPMWorkspace",
			&NPMCustomBuild{
				Location:      rebuild.Location{Dir: "js/packages/pkg", Ref: "the_ref", Repo: "the_repo"},
				NPMVersion:    "10.0.0",
				NodeVersion:   "22.0.0",
				Command:       "build",
				WorkspaceRoot: "js",
				PNPMVersion:   "10.23.0",
				PackTool:      "pnpm",
			},
			rebuild.Instructions{
				Location: rebuild.Location{Dir: "js/packages/pkg", Ref: "the_ref", Repo: "the_repo"},
				Requires: rebuild.RequiredEnv{SystemDeps: []string{"git", "npm"}},
				Source:   "git checkout --force 'the_ref'",
				Deps: `wget -O - https://unofficial-builds.nodejs.org/download/release/v22.0.0/node-v22.0.0-linux-x64-musl.tar.gz | tar xzf - --strip-components=1 -C /usr/local/
(cd /tmp && /usr/local/bin/npm install -g pnpm@10.23.0)
(cd js && CI=true npm_config_manage_package_manager_versions=false pnpm install --frozen-lockfile)`,
				Build: `(cd js && CI=true npm_config_manage_package_manager_versions=false pnpm --filter '{./packages/pkg}...' run --if-present build)
(cd js/packages/pkg && CI=true npm_config_manage_package_manager_versions=false pnpm pack --pack-destination "$PWD")`,
				OutputPath: "js/packages/pkg/the_artifact",
			},
		},
		{
			"CustomBuildPNPMNPMPack",
			&NPMCustomBuild{
				Location:    rebuild.Location{Ref: "the_ref", Repo: "the_repo"},
				NPMVersion:  "10.0.0",
				NodeVersion: "22.0.0",
				Command:     "build",
				PNPMVersion: "10.23.0",
			},
			rebuild.Instructions{
				Location: rebuild.Location{Ref: "the_ref", Repo: "the_repo"},
				Requires: rebuild.RequiredEnv{SystemDeps: []string{"git", "npm"}},
				Source:   "git checkout --force 'the_ref'",
				Deps: `wget -O - https://unofficial-builds.nodejs.org/download/release/v22.0.0/node-v22.0.0-linux-x64-musl.tar.gz | tar xzf - --strip-components=1 -C /usr/local/
(cd /tmp && /usr/local/bin/npm install -g pnpm@10.23.0)
(CI=true npm_config_manage_package_manager_versions=false pnpm install --frozen-lockfile)`,
				Build: `(CI=true npm_config_manage_package_manager_versions=false pnpm run build)
/usr/local/bin/npx --package=npm@10.0.0 -c 'npm pack'`,
				OutputPath: "the_artifact",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			inst, err := tc.strategy.GenerateFor(rebuild.Target{Ecosystem: rebuild.NPM, Package: "the_package", Version: "the_version", Artifact: "the_artifact"}, rebuild.BuildEnv{TimewarpHost: "orange", HasRepo: true})
			if err != nil {
				t.Fatalf("%s: Strategy%v.GenerateFor() failed unexpectedly: %v", tc.name, tc.strategy, err)
			}
			if diff := cmp.Diff(inst, tc.want); diff != "" {
				t.Errorf("Strategy%v.GenerateFor() returned diff (-got +want):\n%s", tc.strategy, diff)
			}
		})
	}
}

func TestNPMPackBuildYAML(t *testing.T) {
	tests := []struct {
		name     string
		build    NPMPackBuild
		wantYAML string
	}{
		{
			name: "full config",
			build: NPMPackBuild{
				Location: rebuild.Location{
					Dir:  "test-dir",
					Repo: "https://example.com/test-repo",
					Ref:  "abc123",
				},
				NPMVersion:      "8.19.3",
				VersionOverride: "2.0.0",
			},
			wantYAML: `
location:
    repo: https://example.com/test-repo
    ref: abc123
    dir: test-dir
npm_version: 8.19.3
version_override: 2.0.0
`,
		},
		{
			name: "minimal config",
			build: NPMPackBuild{
				Location: rebuild.Location{
					Repo: "https://example.com/test-repo",
					Ref:  "abc123",
				},
				NPMVersion: "8.19.3",
			},
			wantYAML: `
location:
    repo: https://example.com/test-repo
    ref: abc123
npm_version: 8.19.3
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Marshal the struct to YAML
			gotYAML, err := yaml.Marshal(tc.build)
			if err != nil {
				t.Fatalf("yaml.Marshal() error = %v", err)
			}

			// Compare generated YAML with expected YAML (normalizing whitespace)
			if diff := cmp.Diff(strings.TrimSpace(tc.wantYAML), strings.TrimSpace(string(gotYAML))); diff != "" {
				t.Errorf("YAML mismatch (-want +got):\n%s", diff)
			}

			// Unmarshal back to struct
			var gotBuild NPMPackBuild
			if err := yaml.Unmarshal(gotYAML, &gotBuild); err != nil {
				t.Fatalf("yaml.Unmarshal() error = %v", err)
			}

			// Compare original struct with round-tripped struct
			if diff := cmp.Diff(tc.build, gotBuild); diff != "" {
				t.Errorf("Round-trip mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestNPMStrategyValidation(t *testing.T) {
	target := rebuild.Target{Ecosystem: rebuild.NPM, Package: "pkg", Version: "1.0.0", Artifact: "pkg-1.0.0.tgz"}
	tests := []struct {
		name     string
		strategy rebuild.Strategy
	}{
		{
			name:     "InvalidWorkspaceRoot",
			strategy: &NPMCustomBuild{NPMVersion: "10.0.0", NodeVersion: "22.0.0", WorkspaceRoot: "../escape"},
		},
		{
			name:     "WorkspaceRootOutsideDir",
			strategy: &NPMCustomBuild{Location: rebuild.Location{Dir: "other/pkg"}, NPMVersion: "10.0.0", NodeVersion: "22.0.0", WorkspaceRoot: "js"},
		},
		{
			name:     "WorkspaceRootEqualsDir",
			strategy: &NPMCustomBuild{Location: rebuild.Location{Dir: "js"}, NPMVersion: "10.0.0", NodeVersion: "22.0.0", WorkspaceRoot: "js"},
		},
		{
			name:     "WorkspaceRootAtRepoRoot",
			strategy: &NPMCustomBuild{NPMVersion: "10.0.0", NodeVersion: "22.0.0", WorkspaceRoot: "."},
		},
		{
			name:     "InvalidPNPMVersion",
			strategy: &NPMCustomBuild{NPMVersion: "10.0.0", NodeVersion: "22.0.0", PNPMVersion: "10.0.0;id"},
		},
		{
			name:     "PackToolPNPMWithoutVersion",
			strategy: &NPMCustomBuild{NPMVersion: "10.0.0", NodeVersion: "22.0.0", PackTool: "pnpm"},
		},
		{
			name:     "UnsupportedPackTool",
			strategy: &NPMCustomBuild{NPMVersion: "10.0.0", NodeVersion: "22.0.0", PNPMVersion: "10.0.0", PackTool: "yarn"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.strategy.GenerateFor(target, rebuild.BuildEnv{}); err == nil {
				t.Errorf("GenerateFor() succeeded, want error")
			}
		})
	}
}

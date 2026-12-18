// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package schema

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/oss-rebuild/pkg/act/api/form"
	"github.com/google/oss-rebuild/pkg/rebuild/cratesio"
	"github.com/google/oss-rebuild/pkg/rebuild/flow"
	"github.com/google/oss-rebuild/pkg/rebuild/npm"
	"github.com/google/oss-rebuild/pkg/rebuild/oci"
	"github.com/google/oss-rebuild/pkg/rebuild/pypi"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"gopkg.in/yaml.v3"
)

// Strategies and their encodings to be used by encode, decode and round trip tests.
var strategies = []struct {
	name        string
	strategy    rebuild.Strategy
	jsonEncoded string
	yamlEncoded string
}{

	{
		name: "PackBuildVersionOverride",
		strategy: &npm.NPMPackBuild{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
			NPMVersion:      "red",
			VersionOverride: "green",
		},
		jsonEncoded: `{"npm_pack_build":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","npm_version":"red","version_override":"green"}}`,
		yamlEncoded: `
npm_pack_build:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
  npm_version: red
  version_override: green
`,
	},
	{
		name: "NPMCustomBuild",
		strategy: &npm.NPMCustomBuild{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
			NPMVersion:      "red",
			VersionOverride: "green",
			Command:         "the_command",
			RegistryTime:    time.Time{},
		},
		jsonEncoded: `{"npm_custom_build":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","npm_version":"red","node_version":"","version_override":"green","command":"the_command","registry_time":"0001-01-01T00:00:00Z"}}`,
		yamlEncoded: `
npm_custom_build:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
  npm_version: red
  node_version: ""
  version_override: green
  command: the_command
  registry_time: 0001-01-01T00:00:00Z
`,
	},
	{
		name: "PureWheelBuild",
		strategy: &pypi.PureWheelBuild{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
			Requirements: []string{"req_a", "req_b"},
		},
		jsonEncoded: `{"pypi_pure_wheel_build":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","python_version":"","requirements":["req_a","req_b"],"registry_time":"0001-01-01T00:00:00Z"}}`,
		yamlEncoded: `
pypi_pure_wheel_build:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
  python_version: ""
  requirements:
    - req_a
    - req_b
`,
	},
	{
		name: "PlatformWheelBuild",
		strategy: &pypi.PlatformWheelBuild{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
			Requirements: []string{"req_a", "req_b"},
			PlatformTag:  "manylinux_2_17_x86_64",
		},
		jsonEncoded: `{"pypi_platform_wheel_build":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","requirements":["req_a","req_b"],"platform_tag":"manylinux_2_17_x86_64","registry_time":"0001-01-01T00:00:00Z"}}`,
		yamlEncoded: `
pypi_platform_wheel_build:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
  requirements:
    - req_a
    - req_b
  platform_tag: manylinux_2_17_x86_64
`,
	},
	{
		name: "PlatformWheelBuildWithTags",
		strategy: &pypi.PlatformWheelBuild{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
			PythonTag:    "cp310",
			ABITag:       "cp310",
			Requirements: []string{"req_a"},
			PlatformTag:  "manylinux_2_28_x86_64",
		},
		jsonEncoded: `{"pypi_platform_wheel_build":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","python_tag":"cp310","abi_tag":"cp310","requirements":["req_a"],"platform_tag":"manylinux_2_28_x86_64","registry_time":"0001-01-01T00:00:00Z"}}`,
		yamlEncoded: `
pypi_platform_wheel_build:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
  python_tag: cp310
  abi_tag: cp310
  requirements:
    - req_a
  platform_tag: manylinux_2_28_x86_64
`,
	},
	{
		name: "PlatformWheelBuildWithBaseImage",
		strategy: &pypi.PlatformWheelBuild{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
			Requirements: []string{"req_a"},
			PlatformTag:  "musllinux_1_2_x86_64",
			BaseImage:    "quay.io/pypa/musllinux_1_2_x86_64:the_tag@sha256:the_digest",
		},
		jsonEncoded: `{"pypi_platform_wheel_build":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","requirements":["req_a"],"platform_tag":"musllinux_1_2_x86_64","registry_time":"0001-01-01T00:00:00Z","base_image":"quay.io/pypa/musllinux_1_2_x86_64:the_tag@sha256:the_digest"}}`,
		yamlEncoded: `
pypi_platform_wheel_build:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
  requirements:
    - req_a
  platform_tag: musllinux_1_2_x86_64
  base_image: quay.io/pypa/musllinux_1_2_x86_64:the_tag@sha256:the_digest
`,
	},
	{
		name: "PlatformWheelBuildWithBuildRoot",
		strategy: &pypi.PlatformWheelBuild{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
			Requirements: []string{"req_a"},
			PlatformTag:  "manylinux2014_x86_64",
			BuildRoot:    "/project",
		},
		jsonEncoded: `{"pypi_platform_wheel_build":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","requirements":["req_a"],"platform_tag":"manylinux2014_x86_64","registry_time":"0001-01-01T00:00:00Z","build_root":"/project"}}`,
		yamlEncoded: `
pypi_platform_wheel_build:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
  requirements:
    - req_a
  platform_tag: manylinux2014_x86_64
  build_root: /project
`,
	},
	{
		name: "PlatformWheelBuildWithBuildEnvPath",
		strategy: &pypi.PlatformWheelBuild{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
			Requirements: []string{"req_a"},
			PlatformTag:  "manylinux2014_x86_64",
			BuildEnvPath: "/tmp/build-env-v9c0qwj_",
		},
		jsonEncoded: `{"pypi_platform_wheel_build":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","requirements":["req_a"],"platform_tag":"manylinux2014_x86_64","registry_time":"0001-01-01T00:00:00Z","build_env_path":"/tmp/build-env-v9c0qwj_"}}`,
		yamlEncoded: `
pypi_platform_wheel_build:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
  requirements:
    - req_a
  platform_tag: manylinux2014_x86_64
  build_env_path: /tmp/build-env-v9c0qwj_
`,
	},
	{
		name: "PlatformWheelBuildWithMesonBuildDir",
		strategy: &pypi.PlatformWheelBuild{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
			Requirements:  []string{"req_a"},
			PlatformTag:   "manylinux2014_x86_64",
			BuildRoot:     "/project",
			BuildEnvPath:  "/tmp/build-env-dfa9bu3d",
			MesonBuildDir: ".mesonpy-0roiogjz",
		},
		jsonEncoded: `{"pypi_platform_wheel_build":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","requirements":["req_a"],"platform_tag":"manylinux2014_x86_64","registry_time":"0001-01-01T00:00:00Z","build_root":"/project","build_env_path":"/tmp/build-env-dfa9bu3d","meson_build_dir":".mesonpy-0roiogjz"}}`,
		yamlEncoded: `
pypi_platform_wheel_build:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
  requirements:
    - req_a
  platform_tag: manylinux2014_x86_64
  build_root: /project
  build_env_path: /tmp/build-env-dfa9bu3d
  meson_build_dir: .mesonpy-0roiogjz
`,
	},
	{
		name: "CratesioCargoPackage",
		strategy: &cratesio.CratesIOCargoPackage{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
			RustVersion: "some_version",
			ExplicitLockfile: &cratesio.ExplicitLockfile{
				LockfileBase64: "lock_base64",
			},
		},
		jsonEncoded: `{"cratesio_cargo_package":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","rust_version":"some_version","explicit_lockfile":{"lockfile_base64":"lock_base64"}}}`,
		yamlEncoded: `
cratesio_cargo_package:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
  rust_version: some_version
  explicit_lockfile:
    lockfile_base64: lock_base64
`,
	},
	{
		name: "CratesioCargoPackageNoLockfile",
		strategy: &cratesio.CratesIOCargoPackage{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
		},
		jsonEncoded: `{"cratesio_cargo_package":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","rust_version":"","explicit_lockfile":null}}`,
		yamlEncoded: `
cratesio_cargo_package:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
`,
	},
	{
		name: "ManualStrategy",
		strategy: &rebuild.ManualStrategy{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
			Build: "foo",
			Deps:  "bar",
		},
		jsonEncoded: `{"manual":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","deps":"bar","build":"foo","requires":{"system_deps":null},"output_path":""}}`,
		yamlEncoded: `
manual:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
  deps: bar
  build: foo
`,
	},
	{
		name: "OCIDockerfileBuild",
		strategy: &oci.DockerfileBuild{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
			Dockerfile: "FROM alpine",
		},
		jsonEncoded: `{"dockerfile_build":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","dockerfile":"FROM alpine"}}`,
		yamlEncoded: `
dockerfile_build:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
  dockerfile: FROM alpine
`,
	},
	{
		name: "WorkflowStrategy",
		strategy: &rebuild.WorkflowStrategy{
			Location: rebuild.Location{
				Dir:  "the_dir",
				Ref:  "the_ref",
				Repo: "the_repo",
			},
			Source: []flow.Step{{Runs: "echo source"}},
		},
		jsonEncoded: `{"flow":{"repo":"the_repo","ref":"the_ref","dir":"the_dir","src":[{"runs":"echo source","needs":null,"uses":"","with":null}],"deps":null,"build":null,"requires":{"system_deps":null},"output_path":"","output_dir":""}}`,
		yamlEncoded: `
flow:
  location:
    repo: the_repo
    ref: the_ref
    dir: the_dir
  src:
    - runs: echo source
`,
	},
}

func normalizeYML(yml string) string {
	return strings.TrimSpace(yml)
}

func TestYamlMarshalStrategy(t *testing.T) {
	for _, tc := range strategies {
		res := new(bytes.Buffer)
		enc := yaml.NewEncoder(res)
		enc.SetIndent(2)
		if err := enc.Encode(NewStrategyOneOf(tc.strategy)); err != nil {
			t.Errorf("%s Marshal StrategyOneOf(%v) failed: %v", tc.name, tc.strategy, err)
		}
		if got, want := normalizeYML(res.String()), normalizeYML(tc.yamlEncoded); got != want {
			t.Errorf("%s Marshal StrategyOneOf(%v) %v", tc.name, tc.strategy, cmp.Diff(got, want))
		}
	}
}

func TestJsonMarshalStrategy(t *testing.T) {
	for _, tc := range strategies {
		res, err := json.Marshal(NewStrategyOneOf(tc.strategy))
		if err != nil {
			t.Errorf("%s Marshal StrategyOneOf(%v) failed: %v", tc.name, tc.strategy, err)
		}
		if got, want := string(res), tc.jsonEncoded; got != want {
			t.Errorf("%s Marshal StrategyOneOf(%v) %v", tc.name, tc.strategy, cmp.Diff(got, want))
		}
	}
}

func TestYamlUnmarshalStrategy(t *testing.T) {
	for _, tc := range strategies {
		var oneof StrategyOneOf
		err := yaml.Unmarshal([]byte(tc.yamlEncoded), &oneof)
		if err != nil {
			t.Errorf("%s Unmarshal StrategyOneOf(%v) failed: %v", tc.name, tc.yamlEncoded, err)
		}
		var s rebuild.Strategy
		s, err = oneof.Strategy()
		if err != nil {
			t.Errorf("%s Unpacking StrategyOneOf(%v) failed: %v", tc.name, oneof, err)
		}
		if got, want := s, tc.strategy; !cmp.Equal(got, want) {
			t.Errorf("%s Unmarshal StrategyOneof diff(%v) \"%v\"", tc.name, tc.yamlEncoded, cmp.Diff(got, want))
		}
	}
}

func TestJsonUnmarshalStrategy(t *testing.T) {
	for _, tc := range strategies {
		var oneof StrategyOneOf
		err := json.Unmarshal([]byte(tc.jsonEncoded), &oneof)
		if err != nil {
			t.Errorf("%s Unmarshal StrategyOneOf(%v) failed: %v", tc.name, tc.jsonEncoded, err)
		}
		var s rebuild.Strategy
		s, err = oneof.Strategy()
		if err != nil {
			t.Errorf("%s Unpacking StrategyOneOf(%v) failed: %v", tc.name, oneof, err)
		}
		if got, want := s, tc.strategy; !cmp.Equal(got, want) {
			t.Errorf("%s Unmarshal StrategyOneof diff(%v) \"%v\"", tc.name, tc.jsonEncoded, cmp.Diff(got, want))
		}
	}
}

func TestYamlMarshalStrategyRoundTrip(t *testing.T) {
	for _, tc := range strategies {
		enc, err := yaml.Marshal(NewStrategyOneOf(tc.strategy))
		if err != nil {
			t.Errorf("%s Marshal StrategyOneOf(%v) failed: %v", tc.name, tc.strategy, err)
		}
		var resOneof StrategyOneOf
		err = yaml.Unmarshal(enc, &resOneof)
		if err != nil {
			t.Errorf("%s Unmarshal StrategyOneof(%v) failed: %v", tc.name, enc, err)
		}
		var res rebuild.Strategy
		res, err = resOneof.Strategy()
		if err != nil {
			t.Errorf("%s Unpacking StrategyOneOf(%v) failed: %v", tc.name, resOneof, err)
		}
		if got, want := res, tc.strategy; !cmp.Equal(got, want) {
			t.Errorf("RoundTrip(%v) %v", tc.strategy, cmp.Diff(got, want))
		}
	}
}

func TestJsonMarshalStrategyRoundTrip(t *testing.T) {
	for _, tc := range strategies {
		enc, err := json.Marshal(NewStrategyOneOf(tc.strategy))
		if err != nil {
			t.Errorf("%s Marshal StrategyOneOf(%v) failed: %v", tc.name, tc.strategy, err)
		}
		var resOneof StrategyOneOf
		err = json.Unmarshal(enc, &resOneof)
		if err != nil {
			t.Errorf("%s Unmarshal StrategyOneof(%v) failed: %v", tc.name, enc, err)
		}
		var res rebuild.Strategy
		res, err = resOneof.Strategy()
		if err != nil {
			t.Errorf("%s Unpacking StrategyOneOf(%v) failed: %v", tc.name, resOneof, err)
		}
		if got, want := res, tc.strategy; !cmp.Equal(got, want) {
			t.Errorf("RoundTrip(%v) %v", tc.strategy, cmp.Diff(got, want))
		}
	}
}

func TestInferenceRequest_Validate(t *testing.T) {
	tests := []struct {
		name         string
		values       url.Values
		wantParseErr bool
		wantErr      bool
	}{
		{
			name: "valid request without strategy hint",
			values: url.Values{
				"ecosystem": []string{"npm"},
				"package":   []string{"lodash"},
				"version":   []string{"4.17.21"},
				"artifact":  []string{"lodash-4.17.21.tgz"},
			},
			wantErr: false,
		},
		{
			name: "valid request with location hint",
			values: url.Values{
				"ecosystem":    []string{"pypi"},
				"package":      []string{"requests"},
				"version":      []string{"2.25.1"},
				"artifact":     []string{"requests-2.25.1.tar.gz"},
				"strategyhint": []string{`{"rebuild_location_hint":{"repo":"https://github.com/psf/requests"}}`},
			},
			wantErr: false,
		},
		{
			name: "invalid request with non-location hint strategy",
			values: url.Values{
				"ecosystem":    []string{"npm"},
				"package":      []string{"express"},
				"version":      []string{"4.17.1"},
				"artifact":     []string{"express.tgz"},
				"strategyhint": []string{`{"npm_pack_build": {}}`},
			},
			wantErr: true,
		},
		{
			name: "invalid request with multiple strategies",
			values: url.Values{
				"ecosystem":    []string{"pypi"},
				"package":      []string{"django"},
				"version":      []string{"3.2.4"},
				"artifact":     []string{"django.whl"},
				"strategyhint": []string{`{"rebuild_location_hint":{},"npm_pack_build":{}}`},
			},
			wantErr: true,
		},
		{
			name: "missing required field (version)",
			values: url.Values{
				"ecosystem": []string{"npm"},
				"package":   []string{"lodash"},
				// missing "version"
				"artifact": []string{"lodash.tgz"},
			},
			wantParseErr: true, // Version is required in the InferenceRequest struct tag
		},
		{
			name: "missing required field (artifact)",
			values: url.Values{
				"ecosystem": []string{"npm"},
				"package":   []string{"lodash"},
				"version":   []string{"4.17.21"},
				// missing "artifact"
			},
			wantErr: true, // Artifact is not required by tag, but Validate() checks for it.
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var req InferenceRequest
			err := form.Unmarshal(tt.values, &req)
			if (err != nil) != tt.wantParseErr {
				t.Fatalf("Failed to decode form values: %v", err)
			}
			if tt.wantParseErr {
				return
			}
			err = req.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("InferenceRequest.Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestInferenceRequest_LocationHint(t *testing.T) {
	tests := []struct {
		name   string
		values url.Values
		want   *rebuild.LocationHint
	}{
		{
			name: "request without strategy hint",
			values: url.Values{
				"ecosystem": []string{"npm"},
				"package":   []string{"lodash"},
				"version":   []string{"4.17.21"},
				"artifact":  []string{"lodash.tgz"},
			},
			want: nil,
		},
		{
			name: "request with location hint",
			values: url.Values{
				"ecosystem":    []string{"pypi"},
				"package":      []string{"requests"},
				"version":      []string{"2.25.1"},
				"artifact":     []string{"requests.whl"},
				"strategyhint": []string{`{"rebuild_location_hint":{"repo":"https://github.com/psf/requests"}}`},
			},
			want: &rebuild.LocationHint{
				Location: rebuild.Location{Repo: "https://github.com/psf/requests"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var req InferenceRequest
			err := form.Unmarshal(tt.values, &req)
			if err != nil {
				t.Fatalf("Failed to decode form values: %v", err)
			}

			got := req.LocationHint()
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("InferenceRequest.LocationHint() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestAgentCreateRequest_Validate(t *testing.T) {
	target := rebuild.Target{
		Ecosystem: rebuild.NPM,
		Package:   "lodash",
		Version:   "4.17.21",
		Artifact:  "lodash-4.17.21.tgz",
	}
	tests := []struct {
		name    string
		req     AgentCreateRequest
		wantErr bool
	}{
		{
			name: "default execution mode",
			req:  AgentCreateRequest{Target: target},
		},
		{
			name: "explicit gcb mode",
			req:  AgentCreateRequest{Target: target, ExecutionMode: AgentExecutionModeGCB},
		},
		{
			name: "scratch mode",
			req:  AgentCreateRequest{Target: target, ExecutionMode: AgentExecutionModeScratch},
		},
		{
			name: "external agent scratch mode",
			req:  AgentCreateRequest{Target: target, ExecutionMode: AgentExecutionModeScratch, ExternalAgent: true},
		},
		{
			name:    "invalid execution mode",
			req:     AgentCreateRequest{Target: target, ExecutionMode: "warp"},
			wantErr: true,
		},
		{
			name:    "incomplete target",
			req:     AgentCreateRequest{Target: rebuild.Target{Ecosystem: rebuild.NPM, Package: "lodash"}},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.req.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr = %t", err, tt.wantErr)
			}
		})
	}
}

func TestRebuildPackageRequest_Validate(t *testing.T) {
	base := RebuildPackageRequest{
		Ecosystem: rebuild.NPM,
		Package:   "lodash",
		Version:   "4.17.21",
		Artifact:  "lodash-4.17.21.tgz",
		ID:        "run-1",
	}
	for _, tc := range []struct {
		name    string
		mutate  func(*RebuildPackageRequest)
		wantErr bool
	}{
		{
			name:   "ValidWithoutAgent",
			mutate: func(*RebuildPackageRequest) {},
		},
		{
			name: "ValidWithAgentPromotion",
			mutate: func(r *RebuildPackageRequest) {
				r.AgentSessionID = "s1"
				r.AgentIterationID = "it1"
			},
		},
		{
			name: "MissingIterationID",
			mutate: func(r *RebuildPackageRequest) {
				r.AgentSessionID = "s1"
			},
			wantErr: true,
		},
		{
			name: "MissingSessionID",
			mutate: func(r *RebuildPackageRequest) {
				r.AgentIterationID = "it1"
			},
			wantErr: true,
		},
		{
			name: "AgentWithUseRepoDefinition",
			mutate: func(r *RebuildPackageRequest) {
				r.AgentSessionID = "s1"
				r.AgentIterationID = "it1"
				r.UseRepoDefinition = true
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := base
			tc.mutate(&req)
			if err := req.Validate(); (err != nil) != tc.wantErr {
				t.Errorf("Validate() error = %v, wantErr = %t", err, tc.wantErr)
			}
		})
	}
}

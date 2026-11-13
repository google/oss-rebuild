// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package gcb

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/go-git/go-billy/v5/memfs"
	"github.com/google/go-cmp/cmp"
	"github.com/google/oss-rebuild/internal/textwrap"
	"github.com/google/oss-rebuild/pkg/build"
	"github.com/google/oss-rebuild/pkg/build/timing"
	"github.com/google/oss-rebuild/pkg/rebuild/flow"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"google.golang.org/api/cloudbuild/v1"
	"gopkg.in/yaml.v3"
)

func TestMakeDockerfile(t *testing.T) {
	type testCase struct {
		name        string
		input       rebuild.Input
		opts        build.PlanOptions
		expected    string
		expectedErr bool
	}

	// Create a basic base image config for testing
	baseImageConfig := build.BaseImageConfig{
		Default: "docker.io/library/alpine:3.19",
	}
	debianBaseImageConfig := build.BaseImageConfig{
		Default: "docker.io/library/debian:stable-20251103-slim",
	}

	testCases := []testCase{
		{
			name: "Basic Usage",
			input: rebuild.Input{
				Target: rebuild.Target{},
				Strategy: &rebuild.ManualStrategy{
					Location: rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
					Requires: rebuild.RequiredEnv{
						SystemDeps: []string{"git", "make"},
					},
					Deps:       "make deps ...",
					Build:      "make build ...",
					OutputPath: "output/foo.tgz",
				},
			},
			opts: build.PlanOptions{
				UseTimewarp:     false,
				UseNetworkProxy: false,
				Resources: build.Resources{
					BaseImageConfig: baseImageConfig,
				},
			},
			expected: `#syntax=docker/dockerfile:1.10
FROM docker.io/library/alpine:3.19
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 apk add git make
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir /src && cd /src
 git clone github.com/example .
 git checkout --force 'main'
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 cd /src
 make deps ...
EOF
RUN sed 's/^ //' <<'EOF' >/build
 set -eux
 make build ...
 mkdir /out && cp /src/output/foo.tgz /out/
EOF
WORKDIR "/src"
ENTRYPOINT ["/bin/sh","/build"]
`,
		},
		{
			name: "Empty System Deps",
			input: rebuild.Input{
				Target: rebuild.Target{},
				Strategy: &rebuild.WorkflowStrategy{
					Requires: rebuild.RequiredEnv{
						SystemDeps: []string{},
					},
					OutputPath: "output/foo.tgz",
				},
			},
			opts: build.PlanOptions{
				UseTimewarp:     false,
				UseNetworkProxy: false,
				Resources: build.Resources{
					BaseImageConfig: baseImageConfig,
				},
			},
			expected: `#syntax=docker/dockerfile:1.10
FROM docker.io/library/alpine:3.19
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir /src && cd /src
EOF
RUN sed 's/^ //' <<'EOF' >/build
 set -eux
 
 mkdir /out && cp /src/output/foo.tgz /out/
EOF
WORKDIR "/src"
ENTRYPOINT ["/bin/sh","/build"]
`,
		},
		{
			name: "Output Path With A Space",
			input: rebuild.Input{
				Target: rebuild.Target{},
				Strategy: &rebuild.WorkflowStrategy{
					OutputPath: "output dir/foo.tgz",
				},
			},
			opts: build.PlanOptions{
				Resources: build.Resources{
					BaseImageConfig: baseImageConfig,
				},
			},
			expected: `#syntax=docker/dockerfile:1.10
FROM docker.io/library/alpine:3.19
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir /src && cd /src
EOF
RUN sed 's/^ //' <<'EOF' >/build
 set -eux
 
 mkdir /out && cp /src/'output dir/foo.tgz' /out/
EOF
WORKDIR "/src"
ENTRYPOINT ["/bin/sh","/build"]
`,
		},
		{
			name: "Nil System Deps",
			input: rebuild.Input{
				Target: rebuild.Target{},
				Strategy: &rebuild.WorkflowStrategy{
					Requires: rebuild.RequiredEnv{
						SystemDeps: nil,
					},
					OutputPath: "output/foo.tgz",
				},
			},
			opts: build.PlanOptions{
				UseTimewarp:     false,
				UseNetworkProxy: false,
				Resources: build.Resources{
					BaseImageConfig: baseImageConfig,
				},
			},
			expected: `#syntax=docker/dockerfile:1.10
FROM docker.io/library/alpine:3.19
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir /src && cd /src
EOF
RUN sed 's/^ //' <<'EOF' >/build
 set -eux
 
 mkdir /out && cp /src/output/foo.tgz /out/
EOF
WORKDIR "/src"
ENTRYPOINT ["/bin/sh","/build"]
`,
		},
		{
			name: "Empty Source, Non-Empty Deps",
			input: rebuild.Input{
				Target: rebuild.Target{},
				Strategy: &rebuild.WorkflowStrategy{
					Requires: rebuild.RequiredEnv{
						SystemDeps: []string{"make"},
					},
					Deps:       []flow.Step{{Runs: "make deps ..."}},
					OutputPath: "output/foo.tgz",
				},
			},
			opts: build.PlanOptions{
				UseTimewarp:     false,
				UseNetworkProxy: false,
				Resources: build.Resources{
					BaseImageConfig: baseImageConfig,
				},
			},
			expected: `#syntax=docker/dockerfile:1.10
FROM docker.io/library/alpine:3.19
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 apk add make
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir /src && cd /src
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 cd /src
 make deps ...
EOF
RUN sed 's/^ //' <<'EOF' >/build
 set -eux
 
 mkdir /out && cp /src/output/foo.tgz /out/
EOF
WORKDIR "/src"
ENTRYPOINT ["/bin/sh","/build"]
`,
		},
		{
			name: "Non-Empty Source, Empty Deps",
			input: rebuild.Input{
				Target: rebuild.Target{},
				Strategy: &rebuild.WorkflowStrategy{
					Source:     []flow.Step{{Runs: "echo source"}},
					OutputPath: "output/foo.tgz",
				},
			},
			opts: build.PlanOptions{
				UseTimewarp:     false,
				UseNetworkProxy: false,
				Resources: build.Resources{
					BaseImageConfig: baseImageConfig,
				},
			},
			expected: `#syntax=docker/dockerfile:1.10
FROM docker.io/library/alpine:3.19
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir /src && cd /src
 echo source
EOF
RUN sed 's/^ //' <<'EOF' >/build
 set -eux
 
 mkdir /out && cp /src/output/foo.tgz /out/
EOF
WORKDIR "/src"
ENTRYPOINT ["/bin/sh","/build"]
`,
		},
		{
			name: "With Timewarp",
			input: rebuild.Input{
				Target: rebuild.Target{},
				Strategy: &rebuild.ManualStrategy{
					Location: rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
					Requires: rebuild.RequiredEnv{
						SystemDeps: []string{"git", "make"},
					},
					Deps:       "make deps ...",
					Build:      "make build ...",
					OutputPath: "output/foo.tgz",
				},
			},
			opts: build.PlanOptions{
				UseTimewarp:     true,
				UseNetworkProxy: false,
				Resources: build.Resources{
					BaseImageConfig: baseImageConfig,
					ToolURLs: map[build.ToolType]string{
						build.TimewarpTool: "https://my-bucket.storage.googleapis.com/timewarp",
					},
				},
			},
			expected: `#syntax=docker/dockerfile:1.10
FROM docker.io/library/alpine:3.19
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 apk add curl
 curl -f https://my-bucket.storage.googleapis.com/timewarp > timewarp
 chmod +x timewarp
 apk add git make
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir /src && cd /src
 git clone github.com/example .
 git checkout --force 'main'
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 ./timewarp -port 8080 &
 while ! nc -z localhost 8080;do sleep 1;done
 cd /src
 make deps ...
EOF
RUN sed 's/^ //' <<'EOF' >/build
 set -eux
 make build ...
 mkdir /out && cp /src/output/foo.tgz /out/
EOF
WORKDIR "/src"
ENTRYPOINT ["/bin/sh","/build"]
`,
		},
		{
			name: "With Timewarp and auth",
			input: rebuild.Input{
				Target: rebuild.Target{},
				Strategy: &rebuild.ManualStrategy{
					Location: rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
					Requires: rebuild.RequiredEnv{
						SystemDeps: []string{"git", "make"},
					},
					Deps:       "make deps ...",
					Build:      "make build ...",
					OutputPath: "output/foo.tgz",
				},
			},
			opts: build.PlanOptions{
				UseTimewarp:     true,
				UseNetworkProxy: false,
				Resources: build.Resources{
					BaseImageConfig: baseImageConfig,
					ToolURLs: map[build.ToolType]string{
						build.TimewarpTool: "https://my-bucket.storage.googleapis.com/timewarp",
					},
					ToolAuthRequired: []string{"https://my-bucket.storage.googleapis.com/"},
				},
			},
			expected: `#syntax=docker/dockerfile:1.10
FROM docker.io/library/alpine:3.19
RUN --mount=type=secret,id=auth_header sed 's/^ //' <<'EOF' | sh
 set -eux
 apk add curl
 curl -f -H @/run/secrets/auth_header https://my-bucket.storage.googleapis.com/timewarp > timewarp
 chmod +x timewarp
 apk add git make
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir /src && cd /src
 git clone github.com/example .
 git checkout --force 'main'
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 ./timewarp -port 8080 &
 while ! nc -z localhost 8080;do sleep 1;done
 cd /src
 make deps ...
EOF
RUN sed 's/^ //' <<'EOF' >/build
 set -eux
 make build ...
 mkdir /out && cp /src/output/foo.tgz /out/
EOF
WORKDIR "/src"
ENTRYPOINT ["/bin/sh","/build"]
`,
		},
		{
			name: "Debian base, with Timewarp",
			input: rebuild.Input{
				Target: rebuild.Target{},
				Strategy: &rebuild.ManualStrategy{
					Location: rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
					Requires: rebuild.RequiredEnv{
						SystemDeps: []string{"git", "make"},
					},
					Deps:       "make deps ...",
					Build:      "make build ...",
					OutputPath: "output/foo.tgz",
				},
			},
			opts: build.PlanOptions{
				UseTimewarp:     true,
				UseNetworkProxy: false,
				Resources: build.Resources{
					BaseImageConfig: debianBaseImageConfig,
					ToolURLs: map[build.ToolType]string{
						build.TimewarpTool: "https://my-bucket.storage.googleapis.com/timewarp",
					},
				},
			},
			expected: `#syntax=docker/dockerfile:1.10
FROM docker.io/library/debian:stable-20251103-slim
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 apt update
 apt install -y curl netcat-openbsd
 curl -f https://my-bucket.storage.googleapis.com/timewarp > timewarp
 chmod +x timewarp
 apt install -y git make
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir /src && cd /src
 git clone github.com/example .
 git checkout --force 'main'
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 ./timewarp -port 8080 &
 while ! nc -z localhost 8080;do sleep 1;done
 cd /src
 make deps ...
EOF
RUN sed 's/^ //' <<'EOF' >/build
 set -eux
 make build ...
 mkdir /out && cp /src/output/foo.tgz /out/
EOF
WORKDIR "/src"
ENTRYPOINT ["/bin/sh","/build"]
`,
		},
		{
			name: "Debian base, with Timewarp and auth",
			input: rebuild.Input{
				Target: rebuild.Target{},
				Strategy: &rebuild.ManualStrategy{
					Location: rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
					Requires: rebuild.RequiredEnv{
						SystemDeps: []string{"git", "make"},
					},
					Deps:       "make deps ...",
					Build:      "make build ...",
					OutputPath: "output/foo.tgz",
				},
			},
			opts: build.PlanOptions{
				UseTimewarp:     true,
				UseNetworkProxy: false,
				Resources: build.Resources{
					BaseImageConfig: debianBaseImageConfig,
					ToolURLs: map[build.ToolType]string{
						build.TimewarpTool: "https://my-bucket.storage.googleapis.com/timewarp",
					},
					ToolAuthRequired: []string{"https://my-bucket.storage.googleapis.com/"},
				},
			},
			expected: `#syntax=docker/dockerfile:1.10
FROM docker.io/library/debian:stable-20251103-slim
RUN --mount=type=secret,id=auth_header sed 's/^ //' <<'EOF' | sh
 set -eux
 apt update
 apt install -y curl netcat-openbsd
 curl -f -H @/run/secrets/auth_header https://my-bucket.storage.googleapis.com/timewarp > timewarp
 chmod +x timewarp
 apt install -y git make
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir /src && cd /src
 git clone github.com/example .
 git checkout --force 'main'
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 ./timewarp -port 8080 &
 while ! nc -z localhost 8080;do sleep 1;done
 cd /src
 make deps ...
EOF
RUN sed 's/^ //' <<'EOF' >/build
 set -eux
 make build ...
 mkdir /out && cp /src/output/foo.tgz /out/
EOF
WORKDIR "/src"
ENTRYPOINT ["/bin/sh","/build"]
`,
		},
		{
			name: "RPM base, with Timewarp",
			input: rebuild.Input{
				Target: rebuild.Target{},
				Strategy: &rebuild.ManualStrategy{
					Location: rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
					Requires: rebuild.RequiredEnv{
						SystemDeps: []string{"git", "make"},
					},
					Deps:       "make deps ...",
					Build:      "make build ...",
					OutputPath: "output/foo.tgz",
				},
			},
			opts: build.PlanOptions{
				UseTimewarp:     true,
				UseNetworkProxy: false,
				Resources: build.Resources{
					BaseImageConfig: build.BaseImageConfig{
						Default: "quay.io/pypa/manylinux2014_x86_64",
					},
					ToolURLs: map[build.ToolType]string{
						build.TimewarpTool: "https://my-bucket.storage.googleapis.com/timewarp",
					},
				},
			},
			expected: `#syntax=docker/dockerfile:1.10
FROM quay.io/pypa/manylinux2014_x86_64
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 yum install -y curl /usr/bin/nc
 curl -f https://my-bucket.storage.googleapis.com/timewarp > timewarp
 chmod +x timewarp
 yum install -y git make
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir /src && cd /src
 git clone github.com/example .
 git checkout --force 'main'
EOF
RUN sed 's/^ //' <<'EOF' | sh
 set -eux
 ./timewarp -port 8080 &
 while ! nc -z localhost 8080;do sleep 1;done
 cd /src
 make deps ...
EOF
RUN sed 's/^ //' <<'EOF' >/build
 set -eux
 make build ...
 mkdir /out && cp /src/output/foo.tgz /out/
EOF
WORKDIR "/src"
ENTRYPOINT ["/bin/sh","/build"]
`,
		},
		{
			name: "Proxy Debian",
			input: rebuild.Input{
				Target: rebuild.Target{},
				Strategy: &rebuild.ManualStrategy{
					Location: rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
					Requires: rebuild.RequiredEnv{
						SystemDeps: []string{"git", "make"},
					},
					Deps:       "make deps ...",
					Build:      "make build ...",
					OutputPath: "output/foo.tgz",
				},
			},
			opts: build.PlanOptions{
				UseTimewarp:     false,
				UseNetworkProxy: true,
				Resources: build.Resources{
					BaseImageConfig: debianBaseImageConfig,
				},
			},
			expected: `#syntax=docker/dockerfile:1.10
FROM docker.io/library/debian:stable-20251103-slim
RUN --mount=type=bind,from=certs,dst=/var/cache/proxy --mount=type=secret,id=PROXYCERT,env=PIP_CERT --mount=type=secret,id=PROXYCERT,env=CURL_CA_BUNDLE --mount=type=secret,id=PROXYCERT,env=NODE_EXTRA_CA_CERTS --mount=type=secret,id=PROXYCERT,env=CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE --mount=type=secret,id=PROXYCERT,env=NIX_SSL_CERT_FILE --mount=type=secret,id=PROXYCERT,env=SSL_CERT_FILE sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir -p /usr/local/share/ca-certificates && cp /var/cache/proxy/proxy.crt /usr/local/share/ca-certificates/proxy.crt
 [ ! -f /etc/ssl/certs/ca-certificates.crt ] || cat /var/cache/proxy/proxy.crt >> /etc/ssl/certs/ca-certificates.crt
 apt update
 apt install -y git make
EOF
RUN --mount=type=secret,id=PROXYCERT,env=PIP_CERT --mount=type=secret,id=PROXYCERT,env=CURL_CA_BUNDLE --mount=type=secret,id=PROXYCERT,env=NODE_EXTRA_CA_CERTS --mount=type=secret,id=PROXYCERT,env=CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE --mount=type=secret,id=PROXYCERT,env=NIX_SSL_CERT_FILE --mount=type=secret,id=PROXYCERT,env=SSL_CERT_FILE sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir /src && cd /src
 git clone github.com/example .
 git checkout --force 'main'
EOF
RUN --mount=type=secret,id=PROXYCERT,env=PIP_CERT --mount=type=secret,id=PROXYCERT,env=CURL_CA_BUNDLE --mount=type=secret,id=PROXYCERT,env=NODE_EXTRA_CA_CERTS --mount=type=secret,id=PROXYCERT,env=CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE --mount=type=secret,id=PROXYCERT,env=NIX_SSL_CERT_FILE --mount=type=secret,id=PROXYCERT,env=SSL_CERT_FILE sed 's/^ //' <<'EOF' | sh
 set -eux
 cd /src
 make deps ...
EOF
RUN sed 's/^ //' <<'EOF' >/build
 set -eux
 make build ...
 mkdir /out && cp /src/output/foo.tgz /out/
EOF
WORKDIR "/src"
ENTRYPOINT ["/bin/sh","/build"]
`,
		},
		{
			name: "Proxy CentOS",
			input: rebuild.Input{
				Target: rebuild.Target{},
				Strategy: &rebuild.ManualStrategy{
					Location: rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
					Requires: rebuild.RequiredEnv{
						SystemDeps: []string{"git", "make"},
					},
					Deps:       "make deps ...",
					Build:      "make build ...",
					OutputPath: "output/foo.tgz",
				},
			},
			opts: build.PlanOptions{
				UseTimewarp:     false,
				UseNetworkProxy: true,
				Resources: build.Resources{
					BaseImageConfig: build.BaseImageConfig{
						Default: "quay.io/pypa/manylinux_2_28_x86_64",
					},
				},
			},
			expected: `#syntax=docker/dockerfile:1.10
FROM quay.io/pypa/manylinux_2_28_x86_64
RUN --mount=type=bind,from=certs,dst=/var/cache/proxy --mount=type=secret,id=PROXYCERT,env=PIP_CERT --mount=type=secret,id=PROXYCERT,env=CURL_CA_BUNDLE --mount=type=secret,id=PROXYCERT,env=NODE_EXTRA_CA_CERTS --mount=type=secret,id=PROXYCERT,env=CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE --mount=type=secret,id=PROXYCERT,env=NIX_SSL_CERT_FILE --mount=type=secret,id=PROXYCERT,env=SSL_CERT_FILE sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir -p /etc/pki/ca-trust/source/anchors && cp /var/cache/proxy/proxy.crt /etc/pki/ca-trust/source/anchors/proxy.crt
 [ ! -f /etc/pki/tls/cert.pem ] || cat /var/cache/proxy/proxy.crt >> /etc/pki/tls/cert.pem
 yum install -y git make
EOF
RUN --mount=type=secret,id=PROXYCERT,env=PIP_CERT --mount=type=secret,id=PROXYCERT,env=CURL_CA_BUNDLE --mount=type=secret,id=PROXYCERT,env=NODE_EXTRA_CA_CERTS --mount=type=secret,id=PROXYCERT,env=CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE --mount=type=secret,id=PROXYCERT,env=NIX_SSL_CERT_FILE --mount=type=secret,id=PROXYCERT,env=SSL_CERT_FILE sed 's/^ //' <<'EOF' | sh
 set -eux
 mkdir /src && cd /src
 git clone github.com/example .
 git checkout --force 'main'
EOF
RUN --mount=type=secret,id=PROXYCERT,env=PIP_CERT --mount=type=secret,id=PROXYCERT,env=CURL_CA_BUNDLE --mount=type=secret,id=PROXYCERT,env=NODE_EXTRA_CA_CERTS --mount=type=secret,id=PROXYCERT,env=CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE --mount=type=secret,id=PROXYCERT,env=NIX_SSL_CERT_FILE --mount=type=secret,id=PROXYCERT,env=SSL_CERT_FILE sed 's/^ //' <<'EOF' | sh
 set -eux
 cd /src
 make deps ...
EOF
RUN sed 's/^ //' <<'EOF' >/build
 set -eux
 make build ...
 mkdir /out && cp /src/output/foo.tgz /out/
EOF
WORKDIR "/src"
ENTRYPOINT ["/bin/sh","/build"]
`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			config := PlannerConfig{
				ServiceAccount: "test@test.iam.gserviceaccount.com",
			}
			instructions, _ := tc.input.Strategy.GenerateFor(tc.input.Target, rebuild.BuildEnv{TimewarpHost: "localhost:8080"})
			planner := NewPlanner(config)
			result, err := planner.generateDockerfile(instructions, tc.input, tc.opts)

			if tc.expectedErr {
				if err == nil {
					t.Errorf("Expected error but got none")
				}
				return
			}

			if err != nil {
				t.Errorf("Unexpected error: %v", err)
				return
			}
			if diff := cmp.Diff(tc.expected, result); diff != "" {
				t.Errorf("Dockerfile mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestGCBPlannerGeneratePlan(t *testing.T) {
	ctx := context.Background()

	config := PlannerConfig{
		ServiceAccount: "test@test.iam.gserviceaccount.com",
	}
	planner := NewPlanner(config)

	baseImageConfig := build.BaseImageConfig{
		Default: "docker.io/library/alpine:3.19",
	}

	input := rebuild.Input{
		Target: rebuild.Target{
			Ecosystem: rebuild.NPM,
			Package:   "test-package",
			Version:   "1.0.0",
			Artifact:  "test-package-1.0.0.tgz",
		},
		Strategy: &rebuild.ManualStrategy{
			Location: rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
			Requires: rebuild.RequiredEnv{
				SystemDeps: []string{"git", "node", "npm"},
			},
			Deps:       "npm install",
			Build:      "npm run build",
			OutputPath: "dist/test-package-1.0.0.tgz",
		},
	}

	opts := build.PlanOptions{
		UseTimewarp:        false,
		UseNetworkProxy:    false,
		SaveContainerImage: true,
		Resources: build.Resources{
			BaseImageConfig: baseImageConfig,
		},
	}

	plan, err := planner.GeneratePlan(ctx, input, opts)
	if err != nil {
		t.Fatalf("GeneratePlan failed: %v", err)
	}

	if plan == nil {
		t.Fatal("Plan should not be nil")
	}

	if plan.Dockerfile == "" {
		t.Error("Dockerfile should not be empty")
	}

	if len(plan.Steps) == 0 {
		t.Error("Steps should not be empty")
	}

	// Check that the plan contains expected Cloud Build steps
	foundBuildStep := false
	foundExtractStep := false
	foundSaveStep := false
	foundUploadStep := false

	for _, step := range plan.Steps {
		if step.Name == "gcr.io/cloud-builders/docker" {
			if step.Script != "" && !foundBuildStep {
				foundBuildStep = true
			} else if len(step.Args) > 0 && step.Args[0] == "cp" {
				foundExtractStep = true
			} else if step.Script != "" && strings.Contains(step.Script, "docker save") {
				foundSaveStep = true
			} else if strings.Contains(step.Script, "gsutil_writeonly") {
				foundUploadStep = true
			}
		}
	}

	if !foundBuildStep {
		t.Error("Expected build step not found")
	}
	if !foundExtractStep {
		t.Error("Expected extract step not found")
	}
	if !foundSaveStep {
		t.Error("Expected save step not found")
	}
	if !foundUploadStep {
		t.Error("Expected upload step not found")
	}
}

func TestGCBPlannerNoSaveWhenFlagFalse(t *testing.T) {
	ctx := context.Background()

	config := PlannerConfig{
		ServiceAccount: "test@test.iam.gserviceaccount.com",
	}
	planner := NewPlanner(config)

	baseImageConfig := build.BaseImageConfig{
		Default: "docker.io/library/alpine:3.19",
	}

	input := rebuild.Input{
		Target: rebuild.Target{
			Ecosystem: rebuild.NPM,
			Package:   "test-package",
			Version:   "1.0.0",
			Artifact:  "test-package-1.0.0.tgz",
		},
		Strategy: &rebuild.ManualStrategy{
			Location: rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
			Requires: rebuild.RequiredEnv{
				SystemDeps: []string{"git", "node", "npm"},
			},
			Deps:       "npm install",
			Build:      "npm run build",
			OutputPath: "dist/test-package-1.0.0.tgz",
		},
	}

	opts := build.PlanOptions{
		SaveContainerImage: false,
		Resources: build.Resources{
			BaseImageConfig: baseImageConfig,
		},
	}

	plan, err := planner.GeneratePlan(ctx, input, opts)
	if err != nil {
		t.Fatalf("GeneratePlan failed: %v", err)
	}

	for _, step := range plan.Steps {
		if step.Script != "" && strings.Contains(step.Script, "docker save") {
			t.Error("Save step should not be present when SaveContainerImage is false")
		}
	}
}

func policyBlock(t *testing.T, hasSysgraph, hasProxy bool) string {
	t.Helper()
	policies, err := renderTetragonPolicies(hasSysgraph, hasProxy)
	if err != nil {
		t.Fatalf("renderTetragonPolicies(%v, %v): %v", hasSysgraph, hasProxy, err)
	}
	var b string
	for i, policy := range policies {
		b += fmt.Sprintf(
			"cat > /workspace/tetragon/policy_%d.yaml <<EOPOLICY\n%sEOPOLICY\ndocker exec tetragon tetra tracingpolicy add /workspace/tetragon/policy_%d.yaml\n",
			i, policy, i)
	}
	return b
}

func TestRenderTetragonPolicies(t *testing.T) {
	type pidSelector struct {
		Operator       string   `yaml:"operator"`
		FollowForks    bool     `yaml:"followForks"`
		IsNamespacePID bool     `yaml:"isNamespacePID"`
		Values         []string `yaml:"values"`
	}
	type tracingPolicy struct {
		Spec struct {
			KProbes []struct {
				Call      string `yaml:"call"`
				Selectors []struct {
					MatchPIDs []pidSelector `yaml:"matchPIDs"`
				} `yaml:"selectors"`
			} `yaml:"kprobes"`
		} `yaml:"spec"`
	}
	for _, tc := range []struct {
		name        string
		hasSysgraph bool
		hasProxy    bool
		wantPIDs    []string
	}{
		{name: "StandardRaw", hasSysgraph: false, hasProxy: false, wantPIDs: []string{"$TETRAGON_PID"}},
		{name: "StandardSysgraph", hasSysgraph: true, hasProxy: false, wantPIDs: []string{"$TETRAGON_PID", "$SYSGRAPH_PID"}},
		{name: "ProxyRaw", hasSysgraph: false, hasProxy: true, wantPIDs: []string{"$TETRAGON_PID", "$PROXY_PID"}},
		{name: "ProxySysgraph", hasSysgraph: true, hasProxy: true, wantPIDs: []string{"$TETRAGON_PID", "$SYSGRAPH_PID", "$PROXY_PID"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policies, err := renderTetragonPolicies(tc.hasSysgraph, tc.hasProxy)
			if err != nil {
				t.Fatalf("renderTetragonPolicies: %v", err)
			}
			for _, raw := range policies {
				var tp tracingPolicy
				if err := yaml.Unmarshal([]byte(raw), &tp); err != nil {
					t.Fatalf("yaml.Unmarshal: %v\n%s", err, raw)
				}
				if len(tp.Spec.KProbes) == 0 {
					t.Fatal("expected at least one kprobe")
				}
				for _, kp := range tp.Spec.KProbes {
					for _, sel := range kp.Selectors {
						for _, mp := range sel.MatchPIDs {
							if mp.Operator != "NotIn" || !mp.FollowForks || mp.IsNamespacePID {
								t.Errorf("kprobe %s matchPIDs = %+v, want NotIn, followForks=true, isNamespacePID=false", kp.Call, mp)
							}
							if diff := cmp.Diff(tc.wantPIDs, mp.Values); diff != "" {
								t.Errorf("kprobe %s matchPIDs.values mismatch (-want +got):\n%s", kp.Call, diff)
							}
						}
					}
				}
			}
		})
	}
}

func TestGCBPlannerRawProxySyscallMonitor(t *testing.T) {
	planner := NewPlanner(PlannerConfig{
		ServiceAccount: "test@test.iam.gserviceaccount.com",
	})
	input := rebuild.Input{
		Target: rebuild.Target{
			Ecosystem: rebuild.NPM,
			Package:   "test-package",
			Version:   "1.0.0",
			Artifact:  "test-package-1.0.0.tgz",
		},
		Strategy: &rebuild.ManualStrategy{
			Location:   rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
			Build:      "npm run build",
			OutputPath: "dist/test-package-1.0.0.tgz",
		},
	}
	plan, err := planner.GeneratePlan(context.Background(), input, build.PlanOptions{
		UseSyscallMonitor: true,
		UseNetworkProxy:   true,
		Resources: build.Resources{
			BaseImageConfig: build.BaseImageConfig{Default: "docker.io/library/alpine:3.19"},
			AssetStore:      rebuild.NewFilesystemAssetStore(memfs.New()),
			ToolURLs: map[build.ToolType]string{
				build.ProxyTool: "https://storage.googleapis.com/bucket/proxy",
			},
		},
	})
	if err != nil {
		t.Fatalf("GeneratePlan: %v", err)
	}
	script := plan.Steps[0].Script
	if !strings.Contains(script, "PROXY_PID=$(docker inspect -f '{{.State.Pid}}' proxy)\n") {
		t.Errorf("script missing PROXY_PID assignment:\n%s", script)
	}
	if strings.Contains(script, "SYSGRAPH_PID") {
		t.Errorf("raw proxy script should not reference SYSGRAPH_PID:\n%s", script)
	}
	if !strings.Contains(script, policyBlock(t, false, true)) {
		t.Errorf("script missing raw proxy policy block:\n%s", script)
	}
}

func TestGCBPlannerBuildScriptWithSyscallMonitor(t *testing.T) {
	ctx := context.Background()

	config := PlannerConfig{
		ServiceAccount: "test@test.iam.gserviceaccount.com",
	}
	planner := NewPlanner(config)

	baseImageConfig := build.BaseImageConfig{
		Default: "docker.io/library/alpine:3.19",
	}

	input := rebuild.Input{
		Target: rebuild.Target{
			Ecosystem: rebuild.NPM,
			Package:   "test-package",
			Version:   "1.0.0",
			Artifact:  "test-package-1.0.0.tgz",
		},
		Strategy: &rebuild.ManualStrategy{
			Location: rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
			Requires: rebuild.RequiredEnv{
				SystemDeps: []string{"git", "node", "npm"},
			},
			Deps:       "npm install",
			Build:      "npm run build",
			OutputPath: "dist/test-package-1.0.0.tgz",
		},
	}

	opts := build.PlanOptions{
		UseSyscallMonitor: true,
		Resources: build.Resources{
			BaseImageConfig: baseImageConfig,
			AssetStore:      rebuild.NewFilesystemAssetStore(memfs.New()),
		},
	}

	plan, err := planner.GeneratePlan(ctx, input, opts)
	if err != nil {
		t.Fatalf("GeneratePlan failed: %v", err)
	}

	want := textwrap.Dedent(`
			#!/usr/bin/env bash
			set -eux
			echo 'Starting rebuild for {Ecosystem:npm Package:test-package Version:1.0.0 Artifact:test-package-1.0.0.tgz}'
			mkdir -p /workspace/tetragon/
			touch /workspace/tetragon.jsonl
			export TID=$(docker run --name=tetragon --detach --pid=host --cgroupns=host --privileged -v=/workspace/tetragon.jsonl:/workspace/tetragon.jsonl -v=/workspace/tetragon/:/workspace/tetragon/ -v=/sys/kernel/btf/vmlinux:/var/lib/tetragon/btf quay.io/cilium/tetragon:v1.4.1 /usr/bin/tetragon --tracing-policy-dir=/workspace/tetragon/ --export-filename=/workspace/tetragon.jsonl --export-file-max-size-mb=2048)
			grep -q "Listening for events..." <(docker logs --follow $TID 2>&1) || (docker logs $TID && exit 1)
			TETRAGON_PID=$(docker inspect -f '{{.State.Pid}}' tetragon)
			`)[1:] + policyBlock(t, false, false) + textwrap.Dedent(`
			cat <<'EOS' | docker buildx build --tag=img -
			`)[1:] + plan.Dockerfile + "\nEOS" + textwrap.Dedent(`

			docker run --name=container img
			echo '=== Build finished, signaling sysgraph to drain ==='
			docker stop -t 30 tetragon
			`)[1:]

	if diff := cmp.Diff(want, plan.Steps[0].Script); diff != "" {
		t.Errorf("build script mismatch (-want +got):\n%s", diff)
	}
}

func TestGCBPlannerBuildScriptWithSysgraph(t *testing.T) {
	ctx := context.Background()

	config := PlannerConfig{
		ServiceAccount: "test@test.iam.gserviceaccount.com",
	}
	planner := NewPlanner(config)

	baseImageConfig := build.BaseImageConfig{
		Default: "docker.io/library/alpine:3.19",
	}

	input := rebuild.Input{
		Target: rebuild.Target{
			Ecosystem: rebuild.NPM,
			Package:   "test-package",
			Version:   "1.0.0",
			Artifact:  "test-package-1.0.0.tgz",
		},
		Strategy: &rebuild.ManualStrategy{
			Location: rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
			Requires: rebuild.RequiredEnv{
				SystemDeps: []string{"git", "node", "npm"},
			},
			Deps:       "npm install",
			Build:      "npm run build",
			OutputPath: "dist/test-package-1.0.0.tgz",
		},
	}

	sysgraphURL := "https://storage.googleapis.com/bucket/tetragon_sysgraph"
	proxyURL := "https://storage.googleapis.com/bucket/proxy"

	for _, tc := range []struct {
		name string
		opts build.PlanOptions
		want func(dockerfile string) string
	}{
		{
			name: "Standard without auth",
			opts: build.PlanOptions{
				UseSyscallMonitor: true,
				Resources: build.Resources{
					BaseImageConfig: baseImageConfig,
					AssetStore:      rebuild.NewFilesystemAssetStore(memfs.New()),
					ToolURLs: map[build.ToolType]string{
						build.TetragonSysgraphTool: sysgraphURL,
					},
				},
			},
			want: func(dockerfile string) string {
				return textwrap.Dedent(`
					#!/usr/bin/env bash
					set -eux
					echo 'Starting rebuild for {Ecosystem:npm Package:test-package Version:1.0.0 Artifact:test-package-1.0.0.tgz}'
					mkdir -p /workspace/tetragon/
					export TID=$(docker run --name=tetragon --detach --pid=host --cgroupns=host --privileged -v=/workspace/tetragon/:/workspace/tetragon/ -v=/sys/kernel/btf/vmlinux:/var/lib/tetragon/btf quay.io/cilium/tetragon:v1.4.1 /usr/bin/tetragon --tracing-policy-dir=/workspace/tetragon/ --server-address=unix:///workspace/tetragon/tetragon.sock --rb-size=10M --rb-queue-size=10M --event-queue-size=10000000)
					grep -q "Listening for events..." <(docker logs --follow $TID 2>&1) || (docker logs $TID && exit 1)
					TETRAGON_PID=$(docker inspect -f '{{.State.Pid}}' tetragon)
					curl -f https://storage.googleapis.com/bucket/tetragon_sysgraph > tetragon_sysgraph
					chmod +x tetragon_sysgraph
					docker run --name=sysgraph --detach --cpu-shares=5120 -v=/workspace/:/workspace/ docker.io/library/alpine:3.21 /workspace/tetragon_sysgraph -server unix:///workspace/tetragon/tetragon.sock -output /workspace/sysgraph.zip
					docker logs --follow sysgraph &
					SYSGRAPH_PID=$(docker inspect -f '{{.State.Pid}}' sysgraph)
					`)[1:] + policyBlock(t, true, false) + textwrap.Dedent(`
					cat <<'EOS' | docker buildx build --tag=img -
					`)[1:] + dockerfile + "\nEOS" + textwrap.Dedent(`

					docker run --name=container img
					echo '=== Build finished, signaling sysgraph to drain ==='
					docker kill -s USR1 sysgraph || true
					docker wait sysgraph || true
					docker stop -t 5 tetragon
					`)[1:]
			},
		},
		{
			name: "Standard with auth",
			opts: build.PlanOptions{
				UseSyscallMonitor: true,
				Resources: build.Resources{
					BaseImageConfig: baseImageConfig,
					AssetStore:      rebuild.NewFilesystemAssetStore(memfs.New()),
					ToolURLs: map[build.ToolType]string{
						build.TetragonSysgraphTool: sysgraphURL,
					},
					ToolAuthRequired: []string{"https://storage.googleapis.com/"},
				},
			},
			want: func(dockerfile string) string {
				return textwrap.Dedent(`
					#!/usr/bin/env bash
					set -eux
					echo 'Starting rebuild for {Ecosystem:npm Package:test-package Version:1.0.0 Artifact:test-package-1.0.0.tgz}'
					mkdir -p /workspace/tetragon/
					export TID=$(docker run --name=tetragon --detach --pid=host --cgroupns=host --privileged -v=/workspace/tetragon/:/workspace/tetragon/ -v=/sys/kernel/btf/vmlinux:/var/lib/tetragon/btf quay.io/cilium/tetragon:v1.4.1 /usr/bin/tetragon --tracing-policy-dir=/workspace/tetragon/ --server-address=unix:///workspace/tetragon/tetragon.sock --rb-size=10M --rb-queue-size=10M --event-queue-size=10000000)
					grep -q "Listening for events..." <(docker logs --follow $TID 2>&1) || (docker logs $TID && exit 1)
					TETRAGON_PID=$(docker inspect -f '{{.State.Pid}}' tetragon)
					curl -H Metadata-Flavor:Google http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/test@test.iam.gserviceaccount.com/token | sed -nE 's/.*"access_token": *"([^"]+)".*/\1/p' > /tmp/token
					(printf "Authorization: Bearer "; cat /tmp/token) > /tmp/auth_header
					curl -f -H @/tmp/auth_header https://storage.googleapis.com/bucket/tetragon_sysgraph > tetragon_sysgraph
					chmod +x tetragon_sysgraph
					docker run --name=sysgraph --detach --cpu-shares=5120 -v=/workspace/:/workspace/ docker.io/library/alpine:3.21 /workspace/tetragon_sysgraph -server unix:///workspace/tetragon/tetragon.sock -output /workspace/sysgraph.zip
					docker logs --follow sysgraph &
					SYSGRAPH_PID=$(docker inspect -f '{{.State.Pid}}' sysgraph)
					`)[1:] + policyBlock(t, true, false) + textwrap.Dedent(`
					cat <<'EOS' | docker buildx build --tag=img -
					`)[1:] + dockerfile + "\nEOS" + textwrap.Dedent(`

					docker run --name=container img
					echo '=== Build finished, signaling sysgraph to drain ==='
					docker kill -s USR1 sysgraph || true
					docker wait sysgraph || true
					docker stop -t 5 tetragon
					`)[1:]
			},
		},
		{
			name: "Proxy without auth",
			opts: build.PlanOptions{
				UseSyscallMonitor: true,
				UseNetworkProxy:   true,
				Resources: build.Resources{
					BaseImageConfig: baseImageConfig,
					AssetStore:      rebuild.NewFilesystemAssetStore(memfs.New()),
					ToolURLs: map[build.ToolType]string{
						build.TetragonSysgraphTool: sysgraphURL,
						build.ProxyTool:            proxyURL,
					},
				},
			},
			want: func(dockerfile string) string {
				return textwrap.Dedent(`
					#!/usr/bin/env bash
					set -eux
					echo 'Starting rebuild for {Ecosystem:npm Package:test-package Version:1.0.0 Artifact:test-package-1.0.0.tgz}'
					curl -f https://storage.googleapis.com/bucket/proxy > proxy
					chmod +x proxy
					docker network create proxynet
					useradd --system proxyu
					uid=$(id -u proxyu)
					dnsIP=$(getent ahostsv4 169.254.169.254)
					dnsIP=${dnsIP%% *}
					mkdir -p /workspace/proxy_sock
					docker run --detach --name=proxy --network=proxynet --privileged -v=/workspace/proxy:/workspace/proxy -v=/workspace/proxy_sock:/workspace/proxy_sock -v=/var/run/docker.sock:/var/run/docker.sock --entrypoint /bin/sh gcr.io/cloud-builders/docker -euxc '
						useradd --system --non-unique --uid '$uid' proxyu
						chown proxyu /workspace/proxy
						chown proxyu /workspace/proxy_sock
						chown proxyu /var/run/docker.sock
						su - proxyu -c "/workspace/proxy \
							-verbose=true \
							-http_addr=:3128 \
							-tls_addr=:3129 \
							-dns_addr=:3153 \
							-dns_upstream='$dnsIP':53 \
							-ctrl_addr=:3127 \
							-docker_addr=unix:///workspace/proxy_sock/docker.sock \
							-docker_socket=/var/run/docker.sock \
							-docker_truststore_env_vars=PIP_CERT,CURL_CA_BUNDLE,NODE_EXTRA_CA_CERTS,CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE,NIX_SSL_CERT_FILE,SSL_CERT_FILE \
							-docker_network=container:build \
							-docker_java_truststore=true"
					'
					proxyIP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' proxy)
					docker network connect cloudbuild proxy
					docker run --detach --name=build --network=proxynet --dns="$proxyIP" -v=/workspace/proxy_sock:/workspace/proxy_sock --entrypoint=/bin/sh gcr.io/cloud-builders/docker -c 'sleep infinity'
					docker exec --privileged build /bin/sh -euxc '
						mkdir -p /var/cache/proxy
						curl -f --retry 5 --retry-connrefused http://proxy:3127/cert > /var/cache/proxy/proxy.crt
						echo "nameserver '$proxyIP'" > /etc/resolv.conf
						iptables -t nat -A OUTPUT -o lo -j RETURN
						iptables -t nat -A OUTPUT -p tcp --dport 3128 -j ACCEPT
						iptables -t nat -A OUTPUT -p tcp --dport 3129 -j ACCEPT
						iptables -t nat -A OUTPUT -p udp --dport 3153 -j ACCEPT
						iptables -t nat -A OUTPUT -p tcp --dport 3153 -j ACCEPT
						iptables -t nat -A OUTPUT -p udp --dport 53 -j DNAT --to-destination '$proxyIP':3153
						iptables -t nat -A OUTPUT -p tcp --dport 53 -j DNAT --to-destination '$proxyIP':3153
						iptables -t nat -A OUTPUT -p tcp --dport 80 -j DNAT --to-destination '$proxyIP':3128
						iptables -t nat -A OUTPUT -p tcp --dport 443 -j DNAT --to-destination '$proxyIP':3129
						iptables -P OUTPUT DROP
						iptables -A OUTPUT -d 127.0.0.11 -j REJECT
						iptables -A OUTPUT -o lo -j ACCEPT
						iptables -A OUTPUT -p tcp -d '$proxyIP' --dport 3128 -j ACCEPT
						iptables -A OUTPUT -p tcp -d '$proxyIP' --dport 3129 -j ACCEPT
						iptables -A OUTPUT -p udp -d '$proxyIP' --dport 3153 -j ACCEPT
						iptables -A OUTPUT -p tcp -d '$proxyIP' --dport 3153 -j ACCEPT
						iptables -A OUTPUT -j REJECT
						if ip6tables -L OUTPUT >/dev/null 2>&1; then
							ip6tables -P OUTPUT DROP
							ip6tables -A OUTPUT -o lo -j ACCEPT
							ip6tables -A OUTPUT -j REJECT
						fi
					'
					mkdir -p /workspace/tetragon/
					export TID=$(docker run --name=tetragon --detach --pid=host --cgroupns=host --privileged -v=/workspace/tetragon/:/workspace/tetragon/ -v=/sys/kernel/btf/vmlinux:/var/lib/tetragon/btf quay.io/cilium/tetragon:v1.4.1 /usr/bin/tetragon --tracing-policy-dir=/workspace/tetragon/ --server-address=unix:///workspace/tetragon/tetragon.sock --rb-size=10M --rb-queue-size=10M --event-queue-size=10000000)
					grep -q "Listening for events..." <(docker logs --follow $TID 2>&1) || (docker logs $TID && exit 1)
					TETRAGON_PID=$(docker inspect -f '{{.State.Pid}}' tetragon)
					curl -f https://storage.googleapis.com/bucket/tetragon_sysgraph > tetragon_sysgraph
					chmod +x tetragon_sysgraph
					docker run --name=sysgraph --detach --cpu-shares=5120 -v=/workspace/:/workspace/ docker.io/library/alpine:3.21 /workspace/tetragon_sysgraph -server unix:///workspace/tetragon/tetragon.sock -output /workspace/sysgraph.zip
					docker logs --follow sysgraph &
					SYSGRAPH_PID=$(docker inspect -f '{{.State.Pid}}' sysgraph)
					PROXY_PID=$(docker inspect -f '{{.State.Pid}}' proxy)
					`)[1:] + policyBlock(t, true, true) + textwrap.Dedent(`
					cat <<'EOS' > /Dockerfile
					`)[1:] + dockerfile + "\nEOS" + textwrap.Dedent(`

					docker cp /Dockerfile build:/Dockerfile
					docker exec build /bin/sh -euxc '
						export DOCKER_HOST=unix:///workspace/proxy_sock/docker.sock PROXYCERT=/usr/local/share/ca-certificates/proxy.crt
						printf "[dns]\nnameservers = [\"%s\"]\n" '$proxyIP' > /buildkitd.toml
						docker buildx create --name proxied --bootstrap --driver docker-container --driver-opt network=container:build --buildkitd-config /buildkitd.toml
						cat /Dockerfile | docker buildx build --builder proxied --build-context certs=/var/cache/proxy --secret id=PROXYCERT --load --tag=img -
						docker run --name=container img
					'
					echo '=== Build finished, signaling sysgraph to drain ==='
					docker kill -s USR1 sysgraph || true
					docker wait sysgraph || true
					docker stop -t 5 tetragon
					curl http://proxy:3127/summary > /workspace/netlog.json
					`)[1:]
			},
		},
		{
			name: "Proxy with TimewarpAuth only",
			opts: build.PlanOptions{
				UseTimewarp:     true,
				UseNetworkProxy: true,
				Resources: build.Resources{
					BaseImageConfig: baseImageConfig,
					AssetStore:      rebuild.NewFilesystemAssetStore(memfs.New()),
					ToolURLs: map[build.ToolType]string{
						build.TimewarpTool: "https://private.storage.googleapis.com/bucket/timewarp",
						build.ProxyTool:    proxyURL,
					},
					ToolAuthRequired: []string{"https://private.storage.googleapis.com/"},
				},
			},
			want: func(dockerfile string) string {
				return textwrap.Dedent(`
					#!/usr/bin/env bash
					set -eux
					echo 'Starting rebuild for {Ecosystem:npm Package:test-package Version:1.0.0 Artifact:test-package-1.0.0.tgz}'
					curl -H Metadata-Flavor:Google http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/test@test.iam.gserviceaccount.com/token | sed -nE 's/.*"access_token": *"([^"]+)".*/\1/p' > /tmp/token
					(printf "Authorization: Bearer "; cat /tmp/token) > /tmp/auth_header
					curl -f https://storage.googleapis.com/bucket/proxy > proxy
					chmod +x proxy
					docker network create proxynet
					useradd --system proxyu
					uid=$(id -u proxyu)
					dnsIP=$(getent ahostsv4 169.254.169.254)
					dnsIP=${dnsIP%% *}
					mkdir -p /workspace/proxy_sock
					docker run --detach --name=proxy --network=proxynet --privileged -v=/workspace/proxy:/workspace/proxy -v=/workspace/proxy_sock:/workspace/proxy_sock -v=/var/run/docker.sock:/var/run/docker.sock --entrypoint /bin/sh gcr.io/cloud-builders/docker -euxc '
						useradd --system --non-unique --uid '$uid' proxyu
						chown proxyu /workspace/proxy
						chown proxyu /workspace/proxy_sock
						chown proxyu /var/run/docker.sock
						su - proxyu -c "/workspace/proxy \
							-verbose=true \
							-http_addr=:3128 \
							-tls_addr=:3129 \
							-dns_addr=:3153 \
							-dns_upstream='$dnsIP':53 \
							-ctrl_addr=:3127 \
							-docker_addr=unix:///workspace/proxy_sock/docker.sock \
							-docker_socket=/var/run/docker.sock \
							-docker_truststore_env_vars=PIP_CERT,CURL_CA_BUNDLE,NODE_EXTRA_CA_CERTS,CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE,NIX_SSL_CERT_FILE,SSL_CERT_FILE \
							-docker_network=container:build \
							-docker_java_truststore=true"
					'
					proxyIP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' proxy)
					docker network connect cloudbuild proxy
					(printf 'HEADER='; cat /tmp/auth_header) > /tmp/envfile
					docker run --detach --name=build --network=proxynet --dns="$proxyIP" -v=/workspace/proxy_sock:/workspace/proxy_sock --entrypoint=/bin/sh --env-file /tmp/envfile gcr.io/cloud-builders/docker -c 'sleep infinity'
					docker exec --privileged build /bin/sh -euxc '
						mkdir -p /var/cache/proxy
						curl -f --retry 5 --retry-connrefused http://proxy:3127/cert > /var/cache/proxy/proxy.crt
						echo "nameserver '$proxyIP'" > /etc/resolv.conf
						iptables -t nat -A OUTPUT -o lo -j RETURN
						iptables -t nat -A OUTPUT -p tcp --dport 3128 -j ACCEPT
						iptables -t nat -A OUTPUT -p tcp --dport 3129 -j ACCEPT
						iptables -t nat -A OUTPUT -p udp --dport 3153 -j ACCEPT
						iptables -t nat -A OUTPUT -p tcp --dport 3153 -j ACCEPT
						iptables -t nat -A OUTPUT -p udp --dport 53 -j DNAT --to-destination '$proxyIP':3153
						iptables -t nat -A OUTPUT -p tcp --dport 53 -j DNAT --to-destination '$proxyIP':3153
						iptables -t nat -A OUTPUT -p tcp --dport 80 -j DNAT --to-destination '$proxyIP':3128
						iptables -t nat -A OUTPUT -p tcp --dport 443 -j DNAT --to-destination '$proxyIP':3129
						iptables -P OUTPUT DROP
						iptables -A OUTPUT -d 127.0.0.11 -j REJECT
						iptables -A OUTPUT -o lo -j ACCEPT
						iptables -A OUTPUT -p tcp -d '$proxyIP' --dport 3128 -j ACCEPT
						iptables -A OUTPUT -p tcp -d '$proxyIP' --dport 3129 -j ACCEPT
						iptables -A OUTPUT -p udp -d '$proxyIP' --dport 3153 -j ACCEPT
						iptables -A OUTPUT -p tcp -d '$proxyIP' --dport 3153 -j ACCEPT
						iptables -A OUTPUT -j REJECT
						if ip6tables -L OUTPUT >/dev/null 2>&1; then
							ip6tables -P OUTPUT DROP
							ip6tables -A OUTPUT -o lo -j ACCEPT
							ip6tables -A OUTPUT -j REJECT
						fi
					'
					cat <<'EOS' > /Dockerfile
					`)[1:] + dockerfile + "\nEOS" + textwrap.Dedent(`

					docker cp /Dockerfile build:/Dockerfile
					docker exec build /bin/sh -euxc '
						export DOCKER_HOST=unix:///workspace/proxy_sock/docker.sock PROXYCERT=/usr/local/share/ca-certificates/proxy.crt HEADER
						printf "[dns]\nnameservers = [\"%s\"]\n" '$proxyIP' > /buildkitd.toml
						docker buildx create --name proxied --bootstrap --driver docker-container --driver-opt network=container:build --buildkitd-config /buildkitd.toml
						cat /Dockerfile | docker buildx build --builder proxied --build-context certs=/var/cache/proxy --secret id=PROXYCERT --secret id=auth_header,env=HEADER --load --tag=img -
						docker run --name=container img
					'
					curl http://proxy:3127/summary > /workspace/netlog.json
					`)[1:]
			},
		},
		{
			name: "Syscall monitor disabled but sysgraph URL set",
			opts: build.PlanOptions{
				UseSyscallMonitor: false,
				Resources: build.Resources{
					BaseImageConfig: baseImageConfig,
					AssetStore:      rebuild.NewFilesystemAssetStore(memfs.New()),
					ToolURLs: map[build.ToolType]string{
						build.TetragonSysgraphTool: sysgraphURL,
					},
				},
			},
			want: func(dockerfile string) string {
				return textwrap.Dedent(`
					#!/usr/bin/env bash
					set -eux
					echo 'Starting rebuild for {Ecosystem:npm Package:test-package Version:1.0.0 Artifact:test-package-1.0.0.tgz}'
					cat <<'EOS' | docker buildx build --tag=img -
					`)[1:] + dockerfile + "\nEOS" + textwrap.Dedent(`

					docker run --name=container img
					`)[1:]
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := planner.GeneratePlan(ctx, input, tc.opts)
			if err != nil {
				t.Fatalf("GeneratePlan failed: %v", err)
			}
			if diff := cmp.Diff(tc.want(plan.Dockerfile), plan.Steps[0].Script); diff != "" {
				t.Errorf("build script mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestGCBPlannerSavePostBuildContainer(t *testing.T) {
	ctx := context.Background()

	config := PlannerConfig{
		ServiceAccount: "test@test.iam.gserviceaccount.com",
	}
	planner := NewPlanner(config)

	baseImageConfig := build.BaseImageConfig{
		Default: "docker.io/library/alpine:3.19",
	}

	input := rebuild.Input{
		Target: rebuild.Target{
			Ecosystem: rebuild.NPM,
			Package:   "test-package",
			Version:   "1.0.0",
			Artifact:  "test-package-1.0.0.tgz",
		},
		Strategy: &rebuild.ManualStrategy{
			Location: rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
			Requires: rebuild.RequiredEnv{
				SystemDeps: []string{"git", "node", "npm"},
			},
			Deps:       "npm install",
			Build:      "npm run build",
			OutputPath: "dist/test-package-1.0.0.tgz",
		},
	}

	opts := build.PlanOptions{
		SavePostBuildContainer: true,
		Resources: build.Resources{
			BaseImageConfig: baseImageConfig,
			AssetStore:      rebuild.NewFilesystemAssetStore(memfs.New()),
			ToolURLs: map[build.ToolType]string{
				build.GSUtilTool: "https://storage.googleapis.com/test-bucket/gsutil_writeonly",
			},
		},
	}

	plan, err := planner.GeneratePlan(ctx, input, opts)
	if err != nil {
		t.Fatalf("GeneratePlan failed: %v", err)
	}

	if len(plan.Steps) != 4 {
		t.Fatalf("Expected 4 steps, got %d", len(plan.Steps))
	}

	// Skip step 0 (build) since its script embeds the full Dockerfile which is tested elsewhere.
	wantSteps := []*cloudbuild.BuildStep{
		{
			Name: "gcr.io/cloud-builders/docker",
			Args: []string{"cp", "container:/out/test-package-1.0.0.tgz", "/workspace/test-package-1.0.0.tgz"},
		},
		{
			Name:   "gcr.io/cloud-builders/docker",
			Script: "docker commit container container-postbuild && docker save container-postbuild | gzip > /workspace/image_postbuild.tgz && docker rmi container-postbuild",
		},
		{
			Name: "gcr.io/cloud-builders/docker",
			Script: `set -eux
curl -f https://storage.googleapis.com/test-bucket/gsutil_writeonly > gsutil_writeonly
chmod +x gsutil_writeonly
./gsutil_writeonly cp /workspace/test-package-1.0.0.tgz file:///npm/test-package/1.0.0/test-package-1.0.0.tgz/test-package-1.0.0.tgz
./gsutil_writeonly cp /workspace/image_postbuild.tgz file:///npm/test-package/1.0.0/test-package-1.0.0.tgz/image_postbuild.tgz
`,
		},
	}
	if diff := cmp.Diff(wantSteps, plan.Steps[1:]); diff != "" {
		t.Errorf("Steps[1:] mismatch (-want +got):\n%s", diff)
	}
}

// countAppended counts the rendered Dockerfile's post-FROM instructions.
// Heredoc bodies are indented by the templates, so instruction keywords at
// column zero are unambiguous.
func countAppended(dockerfile string) int {
	count := 0
	for _, line := range strings.Split(dockerfile, "\n") {
		tok, _, _ := strings.Cut(line, " ")
		switch tok {
		case "RUN", "WORKDIR", "ENTRYPOINT", "COPY", "ENV", "CMD":
			count++
		}
	}
	return count
}

func TestGCBPlannerLayers(t *testing.T) {
	ctx := context.Background()
	planner := NewPlanner(PlannerConfig{ServiceAccount: "test@test.iam.gserviceaccount.com"})
	input := rebuild.Input{
		Target: rebuild.Target{Ecosystem: rebuild.NPM, Package: "test-package", Version: "1.0.0", Artifact: "test-package-1.0.0.tgz"},
		Strategy: &rebuild.ManualStrategy{
			Location:   rebuild.Location{Repo: "github.com/example", Ref: "main", Dir: "src"},
			Deps:       "npm install",
			Build:      "npm run build",
			OutputPath: "dist/test-package-1.0.0.tgz",
		},
	}
	baseOpts := build.PlanOptions{
		Resources: build.Resources{
			BaseImageConfig: build.BaseImageConfig{Default: "docker.io/library/alpine:3.19"},
			ToolURLs: map[build.ToolType]string{
				build.TimewarpTool: "https://example.com/timewarp",
				build.ProxyTool:    "https://example.com/proxy",
			},
		},
	}
	for _, tc := range []struct {
		name   string
		mutate func(*build.PlanOptions)
	}{
		{name: "Standard", mutate: func(o *build.PlanOptions) {}},
		{name: "Monitored", mutate: func(o *build.PlanOptions) { o.UseSyscallMonitor = true }},
		{name: "Proxy", mutate: func(o *build.PlanOptions) { o.UseNetworkProxy = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := baseOpts
			tc.mutate(&opts)
			opts.RecordTimings = true
			plan, err := planner.GeneratePlan(ctx, input, opts)
			if err != nil {
				t.Fatalf("GeneratePlan failed: %v", err)
			}
			l := plan.Layers
			if want := countAppended(plan.Dockerfile); l.Appended != want {
				t.Errorf("Appended = %d, want post-FROM instruction count %d", l.Appended, want)
			}
			if l.Setup != 0 || l.Source != 1 || l.Deps != 2 {
				t.Errorf("offsets = (%d, %d, %d), want (0, 1, 2)", l.Setup, l.Source, l.Deps)
			}
			if want := fmt.Sprintf("--name=container img || { exit %d; } 2>/dev/null", runFailureExitCode); !strings.Contains(plan.Steps[0].Script, want) {
				t.Errorf("main script missing run sentinel %q", want)
			}
			if got := plan.Steps[0].AllowExitCodes; len(got) != 1 || got[0] != runFailureExitCode {
				t.Errorf("main step AllowExitCodes = %v, want [%d]", got, runFailureExitCode)
			}
		})
	}
	t.Run("EmptyDeps", func(t *testing.T) {
		in := input
		in.Strategy = &rebuild.WorkflowStrategy{
			Source:     []flow.Step{{Runs: "echo source"}},
			OutputPath: "dist/test-package-1.0.0.tgz",
		}
		opts := baseOpts
		opts.RecordTimings = true
		plan, err := planner.GeneratePlan(ctx, in, opts)
		if err != nil {
			t.Fatalf("GeneratePlan failed: %v", err)
		}
		if plan.Layers.Deps >= 0 {
			t.Errorf("Deps = %d, want negative without a deps layer", plan.Layers.Deps)
		}
		if want := countAppended(plan.Dockerfile); plan.Layers.Appended != want {
			t.Errorf("Appended = %d, want post-FROM instruction count %d", plan.Layers.Appended, want)
		}
	})
	t.Run("TimingStep", func(t *testing.T) {
		opts := baseOpts
		opts.RecordTimings = true
		plan, err := planner.GeneratePlan(ctx, input, opts)
		if err != nil {
			t.Fatalf("GeneratePlan failed: %v", err)
		}
		if plan.timingStep() < 0 {
			t.Fatal("timingStep() < 0, want appended step")
		}
		script := plan.Steps[plan.timingStep()].Script
		for _, cmd := range []string{"set -ux", "docker inspect container", "docker history --human=false"} {
			if !strings.Contains(script, cmd) {
				t.Errorf("timing step missing %q:\n%s", cmd, script)
			}
		}
		if strings.Contains(script, "set -e") {
			t.Error("timing step must not exit on error")
		}
		extract := slices.IndexFunc(plan.Steps, func(s *cloudbuild.BuildStep) bool {
			return len(s.Args) > 0 && s.Args[0] == "cp"
		})
		if extract < 0 || extract < plan.timingStep() {
			t.Errorf("extract step at %d, timing step at %d, want timing before extract so a sentinel-failed run is observed", extract, plan.timingStep())
		}
	})
	t.Run("NoTimingStepByDefault", func(t *testing.T) {
		plan, err := planner.GeneratePlan(ctx, input, baseOpts)
		if err != nil {
			t.Fatalf("GeneratePlan failed: %v", err)
		}
		if idx := plan.timingStep(); idx >= 0 {
			t.Errorf("timingStep() = %d, want absent", idx)
		}
		if plan.Layers != (timing.Layers{}) {
			t.Errorf("Layers = %+v, want zero without RecordTimings", plan.Layers)
		}
		for _, step := range plan.Steps {
			if strings.Contains(step.Script, "docker history") {
				t.Error("timing step present without RecordTimings")
			}
			if step.AllowExitCodes != nil {
				t.Errorf("AllowExitCodes = %v without RecordTimings, want none", step.AllowExitCodes)
			}
		}
		if strings.Contains(plan.Steps[0].Script, fmt.Sprintf("exit %d", runFailureExitCode)) {
			t.Error("run sentinel present without RecordTimings")
		}
	})
}

func TestGCBPlannerProxyDNSServer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config string
		want   string
	}{
		{name: "Default", config: "", want: "getent ahostsv4 169.254.169.254)"},
		{name: "Configured", config: "8.8.8.8", want: "getent ahostsv4 8.8.8.8)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewPlanner(PlannerConfig{DNSServer: tc.config})
			script, err := p.generateProxyBuildScript(rebuild.Target{Ecosystem: rebuild.NPM, Package: "p", Version: "1", Artifact: "p.tgz"}, "FROM alpine", rebuild.RequiredEnv{}, build.Alpine, build.PlanOptions{UseNetworkProxy: true})
			if err != nil {
				t.Fatalf("generateProxyBuildScript: %v", err)
			}
			if !strings.Contains(script, tc.want) {
				t.Errorf("script lacks %q", tc.want)
			}
		})
	}
}

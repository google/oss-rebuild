// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package npm

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/google/oss-rebuild/internal/semver"
	"github.com/google/oss-rebuild/internal/textwrap"
	"github.com/google/oss-rebuild/pkg/rebuild/flow"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/pkg/errors"
)

type NPMPackBuild struct {
	rebuild.Location
	// NPMVersion is the version of the NPM CLI to use for the build.
	NPMVersion string `json:"npm_version" yaml:"npm_version"`
	// VersionOverride provides an alternative version value to apply to the package.json file.
	VersionOverride string `json:"version_override" yaml:"version_override,omitempty"`
}

var _ rebuild.Strategy = &NPMPackBuild{}

func (b *NPMPackBuild) ToWorkflow() *rebuild.WorkflowStrategy {
	return &rebuild.WorkflowStrategy{
		Location: b.Location,
		Source: []flow.Step{{
			Uses: "git-checkout",
		}},
		Deps: []flow.Step{},
		Build: []flow.Step{{
			Uses: "npm/build/pack",
			With: map[string]string{
				"npmVersion":      b.NPMVersion,
				"versionOverride": b.VersionOverride,
			},
		}},
		OutputDir: b.Location.Dir,
	}
}

// GenerateFor generates the instructions for a NPMPackBuild.
func (b *NPMPackBuild) GenerateFor(t rebuild.Target, be rebuild.BuildEnv) (rebuild.Instructions, error) {
	return b.ToWorkflow().GenerateFor(t, be)
}

// NPMCustomBuild implements a user-specified build script.
type NPMCustomBuild struct {
	rebuild.Location
	NPMVersion        string    `json:"npm_version" yaml:"npm_version"`
	NodeVersion       string    `json:"node_version" yaml:"node_version"`
	VersionOverride   string    `json:"version_override,omitempty" yaml:"version_override,omitempty"`
	Command           string    `json:"command" yaml:"command,omitempty"`
	RegistryTime      time.Time `json:"registry_time" yaml:"registry_time"`
	PrepackRemoveDeps bool      `json:"prepack_remove_deps,omitempty" yaml:"prepack_remove_deps,omitempty"`
	KeepRoot          bool      `json:"keep_root,omitempty" yaml:"keep_root,omitempty"`
	// WorkspaceRoot is the repo-relative directory where dependencies are
	// installed ("." for the repo root). Empty installs in Location.Dir.
	WorkspaceRoot string `json:"workspace_root,omitempty" yaml:"workspace_root,omitempty"`
	// PNPMVersion installs and builds with this pnpm version using a frozen lockfile.
	PNPMVersion string `json:"pnpm_version,omitempty" yaml:"pnpm_version,omitempty"`
	// PackTool selects the CLI used to pack the tarball. Empty defaults to npm.
	PackTool string `json:"pack_tool,omitempty" yaml:"pack_tool,omitempty"`
}

var _ rebuild.Strategy = &NPMCustomBuild{}

func (b *NPMCustomBuild) ToWorkflow() *rebuild.WorkflowStrategy {
	if b.PNPMVersion != "" {
		return b.pnpmWorkflow()
	}
	var registryTime string
	if !b.RegistryTime.IsZero() {
		registryTime = b.RegistryTime.Format(time.RFC3339)
	}
	return &rebuild.WorkflowStrategy{
		Location: b.Location,
		Source: []flow.Step{{
			Uses: "git-checkout",
		}},
		Deps: []flow.Step{{
			Uses: "npm/deps/custom",
			With: map[string]string{
				"registryTime": registryTime,
				"nodeVersion":  b.NodeVersion,
				"npmVersion":   b.NPMVersion,
				"installDir":   cmp.Or(b.WorkspaceRoot, b.Location.Dir),
			},
		}},
		Build: []flow.Step{{
			Uses: "npm/build/custom",
			With: map[string]string{
				"npmVersion":      b.NPMVersion,
				"versionOverride": b.VersionOverride,
				"keepRoot":        fmt.Sprintf("%t", b.KeepRoot),
				"removeDeps":      fmt.Sprintf("%t", b.PrepackRemoveDeps),
				"command":         b.Command,
			},
		}},
		OutputDir: b.Location.Dir,
	}
}

// TODO: Consider moving this to a separate strategy if pnpm-specific options grow.
func (b *NPMCustomBuild) pnpmWorkflow() *rebuild.WorkflowStrategy {
	build := []flow.Step{{
		Uses: "npm/version-override",
		With: map[string]string{"version": b.VersionOverride, "dir": b.Location.Dir},
	}}
	if b.Command != "" {
		dir, args := b.Location.Dir, "run "+b.Command
		if b.WorkspaceRoot != "" {
			// NOTE: Braces are required so pnpm parses the path selector with
			// includeDependencies instead of dropping the trailing ellipsis.
			relDir := strings.TrimPrefix(b.Location.Dir, b.WorkspaceRoot+"/")
			dir, args = b.WorkspaceRoot, fmt.Sprintf("--filter '{./%s}...' run --if-present %s", relDir, b.Command)
		}
		build = append(build, flow.Step{
			Uses: "npm/pnpm",
			With: map[string]string{"dir": dir, "args": args},
		})
	}
	switch b.PackTool {
	case "pnpm":
		// NOTE: pnpm resolves default and relative --pack-destination paths against
		// publishConfig.directory, so pass "$PWD" to keep the tarball in dir.
		// Reference: https://github.com/pnpm/pnpm/blob/release/10/releasing/plugin-commands-publishing/src/pack.ts
		build = append(build, flow.Step{
			Uses: "npm/pnpm",
			With: map[string]string{"dir": b.Location.Dir, "args": `pack --pack-destination "$PWD"`},
		})
	case "", "npm":
		build = append(build, flow.Step{
			Uses: "npm/npx",
			With: map[string]string{
				"command":    "npm pack",
				"npmVersion": b.NPMVersion,
				"dir":        b.Location.Dir,
				"locator":    "/usr/local/bin/",
			},
		})
	default:
		// TODO: Return an error once rebuild.Flowable supports errors (checked in GenerateFor).
	}
	return &rebuild.WorkflowStrategy{
		Location: b.Location,
		Source:   []flow.Step{{Uses: "git-checkout"}},
		Deps: []flow.Step{
			{Uses: "npm/install-node", With: map[string]string{"nodeVersion": b.NodeVersion}},
			{Uses: "npm/install-pnpm", With: map[string]string{"version": b.PNPMVersion}},
			{Uses: "npm/pnpm", With: map[string]string{"dir": cmp.Or(b.WorkspaceRoot, b.Location.Dir), "args": "install --frozen-lockfile"}},
		},
		Build:     build,
		OutputDir: b.Location.Dir,
	}
}

// GenerateFor generates the instructions for a NPMCustomBuild.
func (b *NPMCustomBuild) GenerateFor(t rebuild.Target, be rebuild.BuildEnv) (rebuild.Instructions, error) {
	if b.WorkspaceRoot != "" {
		if err := (rebuild.Location{Dir: b.WorkspaceRoot}).Validate(); err != nil {
			return rebuild.Instructions{}, err
		}
		if err := b.Location.Validate(); err != nil {
			return rebuild.Instructions{}, err
		}
		inRoot := (b.WorkspaceRoot == "." && b.Location.Dir != "" && b.Location.Dir != ".") ||
			strings.HasPrefix(b.Location.Dir, b.WorkspaceRoot+"/")
		if !inRoot {
			return rebuild.Instructions{}, errors.Errorf("workspace_root %q does not contain dir %q", b.WorkspaceRoot, b.Location.Dir)
		}
	}
	if b.PNPMVersion != "" {
		if sv, err := semver.New(b.PNPMVersion); err != nil || sv.Build != "" {
			return rebuild.Instructions{}, errors.Errorf("invalid pnpm version: %q", b.PNPMVersion)
		}
	}
	switch b.PackTool {
	case "", "npm":
	case "pnpm":
		if b.PNPMVersion == "" {
			return rebuild.Instructions{}, errors.New("pack_tool pnpm requires pnpm_version")
		}
	default:
		return rebuild.Instructions{}, errors.Errorf("unsupported pack tool: %q", b.PackTool)
	}
	return b.ToWorkflow().GenerateFor(t, be)
}

func init() {
	for _, t := range toolkit {
		flow.Tools.MustRegister(t)
	}
}

// Base tools for individual operations
var toolkit = []*flow.Tool{
	{
		Name: "npm/version-override",
		Steps: []flow.Step{{
			Runs: textwrap.Dedent(`
				{{if ne .With.version "" -}}
				{{- /* NOTE: Prefer builtin npm for 'npm version' as it wasn't introduced until NPM v6. */ -}}
				PATH=/usr/bin:/bin:/usr/local/bin npm version --ignore-scripts{{if and (ne .With.dir ".") (ne .With.dir "")}} --prefix {{.With.dir}}{{end}} --no-git-tag-version {{.With.version}}
				{{- end -}}`)[1:],
			Needs: []string{"npm"},
		}},
	},
	{
		Name: "npm/npx",
		Steps: []flow.Step{{
			Runs: textwrap.Dedent(`
				{{.With.locator}}npx --package=npm@{{.With.npmVersion}} -c '
						{{- if and (ne .With.dir ".") (ne .With.dir "")}}cd {{.With.dir}} && {{end -}}
						{{.With.command}}'`)[1:],
			Needs: []string{"npm"},
		}},
	},
	{
		Name: "npm/setup-registry",
		Steps: []flow.Step{{
			Runs: textwrap.Dedent(`
				/usr/bin/npm config --location-global set registry {{.BuildEnv.TimewarpURLFromString "npm" .With.registryTime}}
				trap '/usr/bin/npm config --location-global delete registry' EXIT`)[1:],
			Needs: []string{"npm"},
		}},
	},
	{
		Name: "npm/install-node",
		Steps: []flow.Step{{
			Runs: textwrap.Dedent(`
				wget -O - https://unofficial-builds.nodejs.org/download/release/v{{.With.nodeVersion}}/node-v{{.With.nodeVersion}}-linux-x64-musl.tar.gz | tar xzf - --strip-components=1 -C /usr/local/`)[1:],
			Needs: []string{},
		}},
	},
	{
		Name: "npm/install",
		Steps: []flow.Step{
			{
				Uses: "npm/npx",
				With: map[string]string{
					"command": `
						{{- if ne .With.registryTime ""}}npm_config_registry={{.BuildEnv.TimewarpURLFromString "npm" .With.registryTime}} {{end -}}
						npm install --force --no-audit
						{{- /* NOTE: npm 11.3+ drops the registry URL credentials when it rewrites tarball URLs onto the registry host, which timewarp rejects. Fetching tarballs from their original host needs allow-remote as of npm 12. */ -}}
						{{- if ge (cmpSemver .With.npmVersion "11.3.0") 0}} --replace-registry-host=never --allow-remote=all{{end}}`,
					"npmVersion": "{{.With.npmVersion}}",
					"dir":        `{{if ne .With.dir ""}}{{.With.dir}}{{else}}{{.Location.Dir}}{{end}}`,
					"locator":    "{{.With.locator}}",
				},
			},
		},
	},
	{
		Name: "npm/install-pnpm",
		Steps: []flow.Step{{
			// NOTE: Install outside /src so the repo's .npmrc and devEngines do not
			// interfere with installing pnpm itself.
			Runs: `(cd /tmp && /usr/local/bin/npm install -g pnpm@{{.With.version}})`,
		}},
	},
	{
		Name: "npm/pnpm",
		Steps: []flow.Step{{
			Runs: `({{if and (ne .With.dir ".") (ne .With.dir "")}}cd {{.With.dir}} && {{end}}CI=true npm_config_manage_package_manager_versions=false pnpm {{.With.args}})`,
		}},
	},

	// Composite tools for common dependency setups
	{
		Name: "npm/deps/custom",
		Steps: []flow.Step{
			{
				Uses: "npm/install-node",
				With: map[string]string{
					"nodeVersion": "{{.With.nodeVersion}}",
				},
			},
			{
				Uses: "npm/install",
				With: map[string]string{
					"npmVersion":   "{{.With.npmVersion}}",
					"registryTime": "{{.With.registryTime}}",
					"dir":          "{{.With.installDir}}",
					"locator":      "/usr/local/bin/",
				},
			},
		},
	},

	// Composite tools for common build patterns
	{
		Name: "npm/build/pack",
		Steps: []flow.Step{
			{
				Uses: "npm/version-override",
				With: map[string]string{
					"version": "{{.With.versionOverride}}",
					"dir":     "{{.Location.Dir}}",
				},
			},
			{
				Uses: "npm/npx",
				With: map[string]string{
					"command":    "npm pack",
					"npmVersion": "{{.With.npmVersion}}",
					"dir":        "{{.Location.Dir}}",
					"locator":    "/usr/bin/",
				},
			},
		},
	},
	{
		Name: "npm/build/custom",
		Steps: []flow.Step{
			{
				Uses: "npm/version-override",
				With: map[string]string{
					"version": "{{.With.versionOverride}}",
					"dir":     "{{.Location.Dir}}",
				},
			},
			{
				Uses: "npm/npx",
				With: map[string]string{
					"command": `
						{{- if eq .With.keepRoot "true"}}npm config set unsafe-perm true && {{end -}}
						{{- if ne .With.command ""}}npm run {{.With.command}} && {{end -}}
						{{- if eq .With.removeDeps "true"}}rm -rf node_modules && {{end -}}
						npm pack`,
					"npmVersion": "{{.With.npmVersion}}",
					"dir":        "{{.Location.Dir}}",
					"locator":    "/usr/local/bin/",
				},
			},
		},
	},
}

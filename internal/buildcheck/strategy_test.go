// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package buildcheck

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/oss-rebuild/pkg/rebuild/debian"
	"github.com/google/oss-rebuild/pkg/rebuild/flow"
	"github.com/google/oss-rebuild/pkg/rebuild/npm"
	"github.com/google/oss-rebuild/pkg/rebuild/pypi"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
)

func TestVerifyStrategy(t *testing.T) {
	npmTarget := rebuild.Target{Ecosystem: rebuild.NPM, Package: "lodash", Version: "4.17.21", Artifact: "lodash-4.17.21.tgz"}
	pypiTarget := rebuild.Target{Ecosystem: rebuild.PyPI, Package: "requests", Version: "2.31.0", Artifact: "requests-2.31.0-py3-none-any.whl"}
	pypiPlatformTarget := rebuild.Target{Ecosystem: rebuild.PyPI, Package: "requests", Version: "2.31.0", Artifact: "requests-2.31.0-cp311-cp311-manylinux_2_17_x86_64.whl"}
	for _, tc := range []struct {
		name         string
		target       rebuild.Target
		strategy     rebuild.Strategy
		opts         StrategyOptions
		wantApproved bool
		wantReasons  []string
	}{
		{
			name:   "ValidManualStrategy",
			target: npmTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "https://github.com/lodash/lodash", Ref: testCommit},
				Deps:     "npm ci",
				Build:    "npm pack",
				Requires: rebuild.RequiredEnv{SystemDeps: []string{"git", "npm"}},
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash.git"}},
			wantApproved: true,
		},
		{
			name:   "MissingRegistryRepoHeld",
			target: npmTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "https://github.com/attacker/fork", Ref: testCommit},
				Build:    "npm pack",
			},
			opts:         StrategyOptions{},
			wantApproved: false,
			wantReasons:  []string{"unverified_repo_origin"},
		},
		{
			name:   "RepoMismatchHeld",
			target: npmTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "https://github.com/attacker/lodash", Ref: testCommit},
				Build:    "npm pack",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: false,
			wantReasons:  []string{"repo_mismatch:https://github.com/attacker/lodash!=https://github.com/lodash/lodash"},
		},
		{
			name:   "NonCommitRefHeld",
			target: npmTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "https://github.com/lodash/lodash", Ref: "v4.17.21"},
				Build:    "npm pack",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: false,
			wantReasons:  []string{"non_commit_ref:v4.17.21"},
		},
		{
			name:   "CustomBaseImageHeld",
			target: npmTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "https://github.com/lodash/lodash", Ref: testCommit},
				Requires: rebuild.RequiredEnv{BaseImage: "evil.example.com/fake:latest"},
				Build:    "npm pack",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: false,
			wantReasons:  []string{"custom_base_image:evil.example.com/fake:latest"},
		},
		{
			name:   "PrivilegedHeld",
			target: npmTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "https://github.com/lodash/lodash", Ref: testCommit},
				Requires: rebuild.RequiredEnv{Privileged: true},
				Build:    "npm pack",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: false,
			wantReasons:  []string{"privileged_build"},
		},
		{
			name:   "UnverifiedSubmoduleHeld",
			target: npmTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{
					Repo:       "https://github.com/lodash/lodash",
					Ref:        testCommit,
					Submodules: []rebuild.Submodule{{Repo: "https://github.com/other/sub", Ref: testCommit, Dir: "sub"}},
				},
				Build: "npm pack",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: false,
			wantReasons:  []string{"unverified_submodule:sub"},
		},
		{
			name:   "WorkflowGitCheckoutAllowed",
			target: npmTarget,
			strategy: &rebuild.WorkflowStrategy{
				Location: rebuild.Location{Repo: "https://github.com/lodash/lodash", Ref: testCommit},
				Source:   []flow.Step{{Uses: "git-checkout"}},
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: true,
		},
		{
			name:   "WorkflowCustomSourceHeld",
			target: npmTarget,
			strategy: &rebuild.WorkflowStrategy{
				Location: rebuild.Location{Repo: "https://github.com/lodash/lodash", Ref: testCommit},
				Source:   []flow.Step{{Runs: "git fetch origin " + testCommit}},
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: false,
			wantReasons:  []string{"custom_source_step"},
		},
		{
			name:   "WorkflowMultiStepSourceHeld",
			target: npmTarget,
			strategy: &rebuild.WorkflowStrategy{
				Location: rebuild.Location{Repo: "https://github.com/lodash/lodash", Ref: testCommit},
				Source:   []flow.Step{{Uses: "git-checkout"}, {Runs: "git fetch origin " + testCommit}},
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: false,
			wantReasons:  []string{"custom_source_step"},
		},
		{
			name:   "RepoDotGitTrailingSlashAllowed",
			target: npmTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "https://github.com/lodash/lodash.git/", Ref: testCommit},
				Build:    "npm pack",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: true,
		},
		{
			name:   "HTTPRepoURLHeld",
			target: npmTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "http://github.com/lodash/lodash", Ref: testCommit},
				Build:    "npm pack",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: false,
			wantReasons:  []string{"repo_mismatch:http://github.com/lodash/lodash!=https://github.com/lodash/lodash"},
		},
		{
			name:   "InjectedRepoURLHeld",
			target: npmTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "-c remote.origin.fetch=+refs/pull/*:refs/remotes/origin/pr/* https://github.com/lodash/lodash", Ref: testCommit},
				Build:    "npm pack",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: false,
			wantReasons:  []string{"repo_mismatch:-c remote.origin.fetch=+refs/pull/*:refs/remotes/origin/pr/* https://github.com/lodash/lodash!=https://github.com/lodash/lodash"},
		},
		{
			name:   "UnanchoredRepoURLHeld",
			target: npmTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "https://evil.example/github.com/lodash/lodash", Ref: testCommit},
				Build:    "npm pack",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: false,
			wantReasons:  []string{"repo_mismatch:https://evil.example/github.com/lodash/lodash!=https://github.com/lodash/lodash"},
		},
		{
			name:   "PlatformWheelBaseImageAllowed",
			target: pypiPlatformTarget,
			strategy: &pypi.PlatformWheelBuild{
				Location:    rebuild.Location{Repo: "https://github.com/psf/requests", Ref: testCommit},
				PythonTag:   "cp311",
				ABITag:      "cp311",
				PlatformTag: "manylinux_2_17_x86_64",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/psf/requests"}},
			wantApproved: true,
		},
		{
			name:   "PlatformWheelStrategyRejectedForPureWheel",
			target: pypiTarget,
			strategy: &pypi.PlatformWheelBuild{
				Location:    rebuild.Location{Repo: "https://github.com/psf/requests", Ref: testCommit},
				PythonTag:   "cp311",
				ABITag:      "cp311",
				PlatformTag: "manylinux_2_17_x86_64",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/psf/requests"}},
			wantApproved: false,
			wantReasons:  []string{"strategy_target_mismatch:*pypi.PlatformWheelBuild", "custom_base_image:quay.io/pypa/manylinux2014_x86_64"},
		},
		{
			name:         "NilStrategyHeld",
			target:       npmTarget,
			strategy:     nil,
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: false,
			wantReasons:  []string{"missing_strategy"},
		},
		{
			name:   "PureWheelStrategyRejectedForSdist",
			target: rebuild.Target{Ecosystem: rebuild.PyPI, Package: "requests", Version: "2.31.0", Artifact: "requests-2.31.0.tar.gz"},
			strategy: &pypi.PureWheelBuild{
				Location:      rebuild.Location{Repo: "https://github.com/psf/requests", Ref: testCommit},
				PythonVersion: "3.11",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/psf/requests"}},
			wantApproved: false,
			wantReasons:  []string{"strategy_target_mismatch:*pypi.PureWheelBuild"},
		},
		{
			name:   "PureWheelNativeCompilerSystemDepHeld",
			target: pypiTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "https://github.com/psf/requests", Ref: testCommit},
				Requires: rebuild.RequiredEnv{SystemDeps: []string{"git", "gcc", "nodejs"}},
				Build:    "python3 -m build --wheel",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/psf/requests"}},
			wantApproved: false,
			wantReasons:  []string{"disallowed_system_dep:gcc", "disallowed_system_dep:nodejs"},
		},
		{
			name:   "PlatformWheelNativeCompilerSystemDepAllowed",
			target: pypiPlatformTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "https://github.com/psf/requests", Ref: testCommit},
				Requires: rebuild.RequiredEnv{SystemDeps: []string{"git", "gcc", "cargo"}},
				Build:    "python3 -m build --wheel",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/psf/requests"}},
			wantApproved: true,
		},
		{
			name:   "NPMForeignToolchainSystemDepHeld",
			target: npmTarget,
			strategy: &rebuild.ManualStrategy{
				Location: rebuild.Location{Repo: "https://github.com/lodash/lodash", Ref: testCommit},
				Requires: rebuild.RequiredEnv{SystemDeps: []string{"git", "go"}},
				Build:    "npm pack",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/lodash/lodash"}},
			wantApproved: false,
			wantReasons:  []string{"disallowed_system_dep:go"},
		},
		{
			name:   "CrossEcosystemStrategyRejected",
			target: pypiTarget,
			strategy: &npm.NPMPackBuild{
				Location:   rebuild.Location{Repo: "https://github.com/psf/requests", Ref: testCommit},
				NPMVersion: "10.0.0",
			},
			opts:         StrategyOptions{RegistryRepos: []string{"https://github.com/psf/requests"}},
			wantApproved: false,
			wantReasons:  []string{"strategy_target_mismatch:*npm.NPMPackBuild", "disallowed_system_dep:npm"},
		},
		{
			name:   "UnsupportedEcosystemDebian",
			target: rebuild.Target{Ecosystem: rebuild.Debian, Package: "zlib", Version: "1:1.2.13", Artifact: "zlib1g.deb"},
			strategy: &debian.DebianPackage{
				DSC: debian.FileWithChecksum{URL: "https://deb.debian.org/a.dsc"},
			},
			opts:         StrategyOptions{},
			wantApproved: false,
			wantReasons:  []string{"unsupported_ecosystem:debian", "unsupported_strategy:*debian.DebianPackage", "non_commit_ref:", "missing_repo"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := VerifyStrategy(tc.target, tc.strategy, tc.opts)
			if got.Approved != tc.wantApproved {
				t.Errorf("Approved = %v, want %v (reasons=%v)", got.Approved, tc.wantApproved, got.Reasons)
			}
			if diff := cmp.Diff(tc.wantReasons, got.Reasons); diff != "" {
				t.Errorf("Reasons mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

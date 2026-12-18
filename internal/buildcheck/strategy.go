// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package buildcheck

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/google/oss-rebuild/internal/uri"
	"github.com/google/oss-rebuild/pkg/rebuild/cratesio"
	"github.com/google/oss-rebuild/pkg/rebuild/maven"
	"github.com/google/oss-rebuild/pkg/rebuild/npm"
	"github.com/google/oss-rebuild/pkg/rebuild/pypi"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/google/oss-rebuild/pkg/rebuild/rubygems"
)

var (
	commitHexRE     = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	sysDepNameRE    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.+_-]*(?:=[a-zA-Z0-9.+:~_-]+)?$`)
	defaultBuildEnv = rebuild.BuildEnv{TimewarpHost: "localhost:8080"}
)

// StrategyOptions configures strategy shape and source identity verification.
type StrategyOptions struct {
	// RegistryRepos lists canonical source repository URIs declared by the
	// package registry. Empty indicates registry metadata had no repository.
	RegistryRepos []string
}

// VerifyStrategy checks strategy type, source origin, ref format, base image,
// privilege flags, and system dependencies.
func VerifyStrategy(t rebuild.Target, s rebuild.Strategy, opts StrategyOptions) Verdict {
	if s == nil {
		return Verdict{Approved: false, Reasons: []string{"missing_strategy"}}
	}
	inst, err := s.GenerateFor(t, defaultBuildEnv)
	return verifyStrategy(t, s, inst, err, opts)
}

func verifyStrategy(t rebuild.Target, s rebuild.Strategy, inst rebuild.Instructions, genErr error, opts StrategyOptions) Verdict {
	var diags diagnostics
	if _, ok := ecosystemID[t.Ecosystem]; !ok {
		diags.add("unsupported_ecosystem:" + string(t.Ecosystem))
	}
	var allowPlatformBase bool
	switch s := s.(type) {
	case *pypi.PlatformWheelBuild:
		if !isPyPIPlatformWheel(t) {
			diags.add("strategy_target_mismatch:*pypi.PlatformWheelBuild")
		} else {
			allowPlatformBase = true
		}
	case *pypi.PureWheelBuild:
		if t.Ecosystem != rebuild.PyPI || !strings.HasSuffix(t.Artifact, ".whl") || isPyPIPlatformWheel(t) {
			diags.add("strategy_target_mismatch:*pypi.PureWheelBuild")
		}
	case *pypi.SdistBuild:
		if t.Ecosystem != rebuild.PyPI || strings.HasSuffix(t.Artifact, ".whl") {
			diags.add("strategy_target_mismatch:*pypi.SdistBuild")
		}
	case *npm.NPMPackBuild, *npm.NPMCustomBuild:
		if t.Ecosystem != rebuild.NPM {
			diags.add(fmt.Sprintf("strategy_target_mismatch:%T", s))
		}
	case *cratesio.CratesIOCargoPackage:
		if t.Ecosystem != rebuild.CratesIO {
			diags.add(fmt.Sprintf("strategy_target_mismatch:%T", s))
		}
	case *maven.MavenBuild, *maven.GradleBuild:
		if t.Ecosystem != rebuild.Maven {
			diags.add(fmt.Sprintf("strategy_target_mismatch:%T", s))
		}
	case *rubygems.GemBuild:
		if t.Ecosystem != rebuild.RubyGems {
			diags.add(fmt.Sprintf("strategy_target_mismatch:%T", s))
		}
	case *rebuild.ManualStrategy:
	case *rebuild.WorkflowStrategy:
		// Require git-checkout so a completed build proves Ref came from
		// advertised branches or tags rather than a fork or open PR.
		// TODO: Revisit verifying commit reachability directly to avoid
		// coupling to git-checkout and post-build evaluation.
		if len(s.Source) != 1 || s.Source[0].Uses != "git-checkout" {
			diags.add("custom_source_step")
		}
	default:
		diags.add(fmt.Sprintf("unsupported_strategy:%T", s))
	}
	if genErr != nil {
		diags.add("generate_error:" + genErr.Error())
		return Verdict{Approved: false, Reasons: diags.reasons}
	}
	if inst.Requires.Privileged {
		diags.add("privileged_build")
	}
	if img := inst.Requires.BaseImage; img != "" {
		if !allowPlatformBase || (!strings.HasPrefix(img, "quay.io/pypa/manylinux") && !strings.HasPrefix(img, "quay.io/pypa/musllinux")) {
			diags.add("custom_base_image:" + img)
		}
	}
	for _, dep := range inst.Requires.SystemDeps {
		if !sysDepNameRE.MatchString(dep) {
			diags.add("invalid_system_dep:" + dep)
			continue
		}
		if isDisallowedDistroPkg(t, dep) {
			diags.add("disallowed_system_dep:" + dep)
		}
	}
	if !commitHexRE.MatchString(inst.Location.Ref) {
		diags.add("non_commit_ref:" + inst.Location.Ref)
	}
	for _, sub := range inst.Location.Submodules {
		diags.add("unverified_submodule:" + sub.Dir)
	}
	if inst.Location.Repo == "" {
		diags.add("missing_repo")
	} else {
		wantRepos := canonicalRepos(opts.RegistryRepos)
		if len(wantRepos) == 0 {
			diags.add("unverified_repo_origin")
		} else if !matchesCanonicalRepo(inst.Location.Repo, wantRepos) {
			diags.add(fmt.Sprintf("repo_mismatch:%s!=%s", inst.Location.Repo, wantRepos[0]))
		}
	}
	return Verdict{Approved: len(diags.reasons) == 0, Reasons: diags.reasons}
}

func isDisallowedDistroPkg(t rebuild.Target, dep string) bool {
	base, _, _ := strings.Cut(strings.ToLower(dep), "=")
	if t.Ecosystem == rebuild.PyPI && !isPyPIPlatformWheel(t) && matchAnyGlob(nativeCompilerPkgs, base) {
		return true
	}
	return matchAnyGlob(foreignToolchainPkgs(allowedEcosystems(t)), base)
}

func canonicalRepos(raw []string) []string {
	var out []string
	for _, r := range raw {
		out = appendCanonicalRepo(out, r)
	}
	return out
}

func appendCanonicalRepo(dst []string, raw string) []string {
	if raw == "" {
		return dst
	}
	c, err := uri.CanonicalizeRepoURI(raw)
	if err != nil {
		return dst
	}
	for _, prev := range dst {
		if strings.EqualFold(prev, c) {
			return dst
		}
	}
	return append(dst, c)
}

// strictCanonicalRepo requires raw to match its canonical HTTPS repo URI
// (ignoring case and a trailing slash or .git), since CanonicalizeRepoURI
// matches well-known hosts anywhere in the input string and git-checkout
// interpolates repo URLs unquoted.
func strictCanonicalRepo(raw string) (string, bool) {
	canon, err := uri.CanonicalizeRepoURI(raw)
	if err != nil || !strings.EqualFold(trimRepoSuffix(raw), trimRepoSuffix(canon)) {
		return "", false
	}
	return canon, true
}

func trimRepoSuffix(s string) string {
	return strings.TrimSuffix(strings.TrimSuffix(s, "/"), ".git")
}

func matchesCanonicalRepo(raw string, allowed []string) bool {
	if raw == "" || len(allowed) == 0 {
		return false
	}
	got, ok := strictCanonicalRepo(raw)
	if !ok {
		return false
	}
	for _, want := range allowed {
		if strings.EqualFold(got, want) {
			return true
		}
	}
	return false
}

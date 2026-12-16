// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

// Package buildcheck evaluates deterministic policy checks on an
// agent-produced build strategy and its captured network activity.
package buildcheck

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/oss-rebuild/internal/netclassify"
	"github.com/google/oss-rebuild/internal/uri"
	"github.com/google/oss-rebuild/pkg/proxy/netlog"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
)

// Bounds on stored reasons keep persisted Firestore records compact.
const (
	maxDiagnostics         = 20
	maxDiagnosticsPerGroup = 3
	maxDiagnosticBytes     = 512
)

var (
	pep503SepRE   = regexp.MustCompile(`[-_.]+`)
	gitObjPackRE  = regexp.MustCompile(`^/objects/pack/pack-(?:[a-f0-9]{40}|[a-f0-9]{64})\.(?:idx|pack)$`)
	gitObjLooseRE = regexp.MustCompile(`^/objects/[a-f0-9]{2}/(?:[a-f0-9]{38}|[a-f0-9]{62})$`)

	ecosystemID = map[rebuild.Ecosystem]string{
		rebuild.PyPI:     "pypi",
		rebuild.NPM:      "npm",
		rebuild.CratesIO: "cargo",
		rebuild.Maven:    "maven",
		rebuild.RubyGems: "rubygems",
	}

	// plainHTTPHosts lists OS package mirrors whose clients verify signed
	// indexes and may fetch over plain HTTP (Debian, Ubuntu, and older Alpine
	// images).
	plainHTTPHosts = map[string]bool{
		"deb.debian.org":         true,
		"security.debian.org":    true,
		"archive.ubuntu.com":     true,
		"security.ubuntu.com":    true,
		"dl-cdn.alpinelinux.org": true,
	}

	// Distro package patterns use path.Match syntax against lowercased names.
	nativeCompilerPkgs = []string{
		"gcc", "gcc-*", "g++", "g++-*", "clang", "clang-*", "llvm", "llvm-*",
		"lld", "lld-*", "binutils", "binutils-*", "cc", "c++", "cpp",
		"gfortran", "gfortran-*", "nasm", "yasm",
		"make", "cmake", "ninja", "ninja-build", "meson",
		"autoconf", "automake", "libtool", "pkgconf", "pkg-config",
		"build-base", "build-essential",
		"musl-dev", "libc-dev", "libc6-dev", "libc6-dev-*", "linux-headers",
		"python3-dev", "python-dev", "libpython3-dev",
		"python3.*-dev", "libpython3.*-dev",
		"swig", "bison", "flex", "cython", "cython3",
	}

	distroToolchainPkgs = map[string][]string{
		"cargo":    {"rust", "rustc", "rustc-*", "cargo", "cargo-*", "rustup"},
		"go":       {"go", "golang", "golang-*"},
		"npm":      {"nodejs", "nodejs-*", "npm", "yarn", "yarnpkg", "pnpm"},
		"rubygems": {"ruby", "ruby-*", "ruby[234].*", "rubygems", "rubygems-integration", "bundler"},
		"maven":    {"maven", "gradle", "ant", "openjdk*", "default-jdk*", "default-jre*"},
		"pypi":     {"uv"},
	}
)

// Verdict is the outcome of a verification gate.
type Verdict struct {
	Approved bool
	Reasons  []string
}

// NetlogOptions configures network log verification.
type NetlogOptions struct {
	PrebuildBucket string
}

// httpValidator inspects a classified request and returns a denial reason, or
// the empty string if the request passes.
type httpValidator func(req netlog.HTTPRequestLog, res netclassify.Resource) string

// VerifyNetlog evaluates every HTTP and DNS request logged during a proxied
// rebuild against the automated approval policy.
func VerifyNetlog(t rebuild.Target, loc rebuild.Location, act netlog.NetworkActivityLog, opts NetlogOptions) Verdict {
	if len(act.HTTPRequests) == 0 {
		return Verdict{Approved: false, Reasons: []string{"empty_netlog"}}
	}
	wantHost, wantPath := canonicalGitRepo(loc.Repo)
	var wantGitHubRepo string
	if wantHost == "github.com" {
		wantGitHubRepo = strings.TrimPrefix(wantPath, "/")
	}
	validators := httpValidators(t, wantGitHubRepo)
	var diags diagnostics
	httpHosts := map[string]bool{}
	sawSourceGit := false
	for _, req := range act.HTTPRequests {
		if wantHost != "" && wantHost != "github.com" {
			if matched, isFetch := matchCanonicalGit(req.Scheme, req.Method, req.Host, req.Path, wantHost, wantPath); matched {
				sawSourceGit = sawSourceGit || isFetch
				httpHosts[wantHost] = true
				continue
			}
		}
		if matchPrebuildGCS(req.Scheme, req.Method, req.Host, req.Path, opts.PrebuildBucket) {
			httpHosts[req.Host] = true
			continue
		}
		res, err := netclassify.ClassifyRequest(req.Scheme, req.Host, req.Path)
		if errors.Is(err, netclassify.ErrUnclean) {
			diags.add("unclean_url:" + req.Host + req.Path)
			continue
		}
		if err != nil {
			diags.add("unclassified_url:" + req.Host + req.Path)
			continue
		}
		if reason := firstDenial(validators, req, res); reason != "" {
			diags.add(reason)
			continue
		}
		if wantGitHubRepo != "" && res.Ecosystem == "github" && res.Kind == netclassify.KindGit && strings.EqualFold(res.Repo, wantGitHubRepo) &&
			(req.Method == http.MethodPost || !strings.HasSuffix(req.Path, "/git-upload-pack")) {
			sawSourceGit = true
		}
		httpHosts[res.Host] = true
	}
	if !sawSourceGit {
		diags.add("missing_source_git_fetch")
	}
	verifyDNS(t, act.DNSRequests, httpHosts, &diags)
	return Verdict{
		Approved: len(diags.reasons) == 0,
		Reasons:  diags.reasons,
	}
}

func httpValidators(t rebuild.Target, wantGitHubRepo string) []httpValidator {
	platformWheel := isPyPIPlatformWheel(t)
	ecos := allowedEcosystems(t)
	var gitRepos []string
	if wantGitHubRepo != "" {
		gitRepos = append(gitRepos, wantGitHubRepo)
	}
	if slices.Contains(ecos, "cargo") {
		gitRepos = append(gitRepos, "rust-lang/crates.io-index")
	}
	vs := []httpValidator{
		requireHTTPSExcept(plainHTTPHosts),
		requireReadOrPost(
			allowGitUploadPack,
			allowMetadataPost("npm",
				"/-/npm/v1/security/advisories/bulk",
				"/-/npm/v1/security/audits",
				"/-/npm/v1/security/audits/quick",
			),
		),
		// Shared infra ecosystems (github, docker, docker-blob, alpine, deb) are
		// permitted here and narrowed by the validators that follow.
		requireEcosystem(ecos...),
		requireGitHubRepo(gitRepos...),
		denyDistroPkgs(foreignToolchainPkgs(ecos)),
		denySelfPackage(t, ecosystemID[t.Ecosystem]),
	}
	if !platformWheel {
		vs = append(vs, denyQuay)
	}
	if t.Ecosystem == rebuild.PyPI && !platformWheel {
		vs = append(vs, denyDistroPkgs(nativeCompilerPkgs))
	}
	return vs
}

func firstDenial(vs []httpValidator, req netlog.HTTPRequestLog, res netclassify.Resource) string {
	for _, v := range vs {
		if reason := v(req, res); reason != "" {
			return reason
		}
	}
	return ""
}

func requireHTTPSExcept(plainHosts map[string]bool) httpValidator {
	return func(req netlog.HTTPRequestLog, res netclassify.Resource) string {
		if req.Scheme == "http" && !plainHosts[res.Host] {
			return "disallowed_scheme:http:" + res.Host
		}
		return ""
	}
}

func requireReadOrPost(allowPost ...func(netlog.HTTPRequestLog, netclassify.Resource) bool) httpValidator {
	return func(req netlog.HTTPRequestLog, res netclassify.Resource) string {
		switch req.Method {
		case http.MethodGet, http.MethodHead:
			return ""
		case http.MethodPost:
			for _, allow := range allowPost {
				if allow(req, res) {
					return ""
				}
			}
		}
		return fmt.Sprintf("disallowed_method:%s:%s%s", req.Method, req.Host, req.Path)
	}
}

func allowGitUploadPack(req netlog.HTTPRequestLog, res netclassify.Resource) bool {
	return res.Kind == netclassify.KindGit && strings.HasSuffix(req.Path, "/git-upload-pack")
}

func allowMetadataPost(eco string, paths ...string) func(netlog.HTTPRequestLog, netclassify.Resource) bool {
	return func(req netlog.HTTPRequestLog, res netclassify.Resource) bool {
		return res.Kind == netclassify.KindMetadata && res.Ecosystem == eco && slices.Contains(paths, strings.TrimSuffix(req.Path, "/"))
	}
}

func requireEcosystem(allowed ...string) httpValidator {
	return func(_ netlog.HTTPRequestLog, res netclassify.Resource) string {
		switch res.Ecosystem {
		case "github", "docker", "docker-blob", "alpine", "deb":
			return ""
		}
		if slices.Contains(allowed, res.Ecosystem) {
			return ""
		}
		return fmt.Sprintf("disallowed_ecosystem:%s:%s", res.Ecosystem, res.Host)
	}
}

func requireGitHubRepo(allowed ...string) httpValidator {
	return func(_ netlog.HTTPRequestLog, res netclassify.Resource) string {
		if res.Ecosystem != "github" {
			return ""
		}
		if res.Kind != netclassify.KindGit && res.Kind != netclassify.KindMetadata {
			return "disallowed_ecosystem:github:" + res.Host
		}
		for _, repo := range allowed {
			if strings.EqualFold(res.Repo, repo) {
				return ""
			}
		}
		return "disallowed_git_repo:" + res.Repo
	}
}

func denyQuay(_ netlog.HTTPRequestLog, res netclassify.Resource) string {
	if (res.Ecosystem == "docker" || res.Ecosystem == "docker-blob") &&
		(res.Host == "quay.io" || strings.HasSuffix(res.Host, ".quay.io")) {
		return "disallowed_registry_host:" + res.Host
	}
	return ""
}

func denyDistroPkgs(patterns []string) httpValidator {
	return func(_ netlog.HTTPRequestLog, res netclassify.Resource) string {
		if (res.Ecosystem == "alpine" || res.Ecosystem == "deb") && res.Kind == netclassify.KindArtifact {
			base, _, _ := strings.Cut(strings.ToLower(res.Package), "=")
			if matchAnyGlob(patterns, base) {
				return "disallowed_toolchain_pkg:" + res.Package
			}
		}
		return ""
	}
}

func denySelfPackage(t rebuild.Target, targetEco string) httpValidator {
	targetNorm := normalizePackage(t.Ecosystem, t.Package)
	return func(req netlog.HTTPRequestLog, res netclassify.Resource) string {
		if targetEco == "" || targetNorm == "" || res.Ecosystem != targetEco {
			return ""
		}
		if (res.Package == "" || normalizePackage(t.Ecosystem, res.Package) != targetNorm) &&
			!matchesTargetFilename(t, targetNorm, res, req.Path) {
			return ""
		}
		switch res.Kind {
		case netclassify.KindArtifact:
			return "self_package_artifact:" + res.PURL
		case netclassify.KindMetadata:
			// Compact and simple package indexes return only dependency and
			// checksum metadata with no artifact or package source content.
			switch res.Ecosystem {
			case "cargo":
				if res.Host == "index.crates.io" || res.Host == "raw.githubusercontent.com" {
					return ""
				}
			case "rubygems":
				if (res.Host == "index.rubygems.org" || res.Host == "rubygems.org" || res.Host == "api.rubygems.org") && strings.HasPrefix(req.Path, "/info/") {
					return ""
				}
			case "pypi":
				if res.Host == "pypi.org" && strings.HasPrefix(req.Path, "/simple/") {
					return ""
				}
			}
			return "self_package_metadata:" + res.Host + req.Path
		}
		return ""
	}
}

func verifyDNS(t rebuild.Target, queries []netlog.DNSRequestLog, httpHosts map[string]bool, diags *diagnostics) {
	if len(queries) == 0 {
		return
	}
	allowedHosts := maps.Clone(httpHosts)
	allowedSRV := map[string]bool{}
	if httpHosts["deb.debian.org"] {
		allowedSRV["_http._tcp.deb.debian.org"] = true
		allowedHosts["debian.map.fastlydns.net"] = true
	}
	switch t.Ecosystem {
	case rebuild.NPM:
		allowedHosts["registry.npmjs.org"] = true
	case rebuild.RubyGems:
		allowedSRV["_rubygems._tcp.rubygems.org"] = true
	}
	for _, dq := range queries {
		name := strings.TrimSuffix(strings.ToLower(dq.Name), ".")
		switch {
		case name == "", name == "localhost", strings.HasSuffix(name, ".localhost"):
			continue
		// ProxyDNS refuses .arpa queries locally with NXDOMAIN without forwarding upstream.
		case dq.Type == "PTR" && (strings.HasSuffix(name, ".in-addr.arpa") || strings.HasSuffix(name, ".ip6.arpa")):
			continue
		case dq.Type == "SRV" && allowedSRV[name]:
			continue
		}
		if dq.Type != "A" && dq.Type != "AAAA" {
			diags.add(fmt.Sprintf("dns_qtype:%s:%s", dq.Type, name))
		}
		if !allowedHosts[name] {
			diags.add("dns_unseen_host:" + name)
		}
	}
}

func isPyPIPlatformWheel(t rebuild.Target) bool {
	return t.Ecosystem == rebuild.PyPI &&
		strings.HasSuffix(t.Artifact, ".whl") &&
		!strings.HasSuffix(t.Artifact, "-none-any.whl")
}

func allowedEcosystems(t rebuild.Target) []string {
	var ecos []string
	if id := ecosystemID[t.Ecosystem]; id != "" {
		ecos = append(ecos, id)
	}
	if isPyPIPlatformWheel(t) {
		ecos = append(ecos, "cargo")
	}
	return ecos
}

func foreignToolchainPkgs(allowedEcos []string) []string {
	var patterns []string
	for eco, pkgs := range distroToolchainPkgs {
		if !slices.Contains(allowedEcos, eco) {
			patterns = append(patterns, pkgs...)
		}
	}
	return patterns
}

func matchAnyGlob(patterns []string, s string) bool {
	for _, pat := range patterns {
		ok, err := path.Match(pat, s)
		if err != nil {
			panic(fmt.Sprintf("invalid package glob %q: %v", pat, err))
		}
		if ok {
			return true
		}
	}
	return false
}

func canonicalGitRepo(repoURI string) (host, repoPath string) {
	c, err := uri.CanonicalizeRepoURI(repoURI)
	if err != nil {
		return "", ""
	}
	u, err := url.Parse(c)
	if err != nil || u.Scheme != "https" || u.Host == "" || strings.Contains(u.Host, ":") || strings.HasSuffix(u.Host, ".") {
		return "", ""
	}
	p := strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), ".git")
	if p == "" || p == "/" {
		return "", ""
	}
	return u.Host, p
}

func matchPrebuildGCS(scheme, method, rawHost, rawPath, bucket string) bool {
	if bucket == "" || scheme != "https" || rawHost != "storage.googleapis.com" {
		return false
	}
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	p, ok := netclassify.CleanPath(rawPath)
	if !ok {
		return false
	}
	// Reject JSON API endpoints even if a bucket shared their leading segment.
	for _, prefix := range []string{"/storage/", "/download/storage/", "/upload/storage/", "/batch/storage/"} {
		if strings.HasPrefix(p, prefix) {
			return false
		}
	}
	obj, ok := strings.CutPrefix(p, "/"+bucket+"/")
	return ok && obj != ""
}

func matchCanonicalGit(scheme, method, rawHost, rawPath, wantHost, wantPath string) (matched, isFetch bool) {
	if scheme != "https" || rawHost != wantHost {
		return false, false
	}
	p, ok := netclassify.CleanPath(rawPath)
	if !ok {
		return false, false
	}
	lp := strings.ToLower(p)
	lwant := strings.ToLower(wantPath)
	var suffix string
	switch {
	case strings.HasPrefix(lp, lwant+".git/"):
		suffix = p[len(lwant)+len(".git"):]
	case strings.HasPrefix(lp, lwant+"/"):
		suffix = p[len(lwant):]
	default:
		return false, false
	}
	switch {
	case suffix == "/info/refs" || suffix == "/HEAD" || suffix == "/objects/info/packs" || suffix == "/objects/info/alternates":
		return method == http.MethodGet || method == http.MethodHead, false
	case suffix == "/git-upload-pack":
		return method == http.MethodPost, true
	case gitObjLooseRE.MatchString(suffix) || gitObjPackRE.MatchString(suffix):
		return method == http.MethodGet || method == http.MethodHead, true
	default:
		return false, false
	}
}

// matchesTargetFilename fails closed on filename-only endpoints where a
// hyphenated package name and version cannot always be split unambiguously
// (such as legacy numeric post-release sdists or multi-hyphen gem names).
func matchesTargetFilename(t rebuild.Target, targetNorm string, res netclassify.Resource, rawPath string) bool {
	switch t.Ecosystem {
	case rebuild.PyPI:
		if res.Host != "files.pythonhosted.org" {
			return false
		}
	case rebuild.RubyGems:
		if !strings.HasPrefix(rawPath, "/gems/") && !strings.HasPrefix(rawPath, "/downloads/") && !strings.HasPrefix(rawPath, "/quick/Marshal.4.8/") {
			return false
		}
	default:
		return false
	}
	p, ok := netclassify.CleanPath(rawPath)
	if !ok {
		return false
	}
	base := path.Base(p)
	if t.Artifact != "" && strings.EqualFold(base, t.Artifact) {
		return true
	}
	rest, ok := strings.CutPrefix(normalizePackage(t.Ecosystem, base), targetNorm+"-")
	return ok && len(rest) > 0 && rest[0] >= '0' && rest[0] <= '9'
}

func normalizePackage(eco rebuild.Ecosystem, name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	switch eco {
	case rebuild.PyPI:
		return pep503SepRE.ReplaceAllString(s, "-")
	case rebuild.CratesIO:
		return strings.ReplaceAll(s, "_", "-")
	default:
		return s
	}
}

type diagnostics struct {
	reasons []string
	groups  map[string]int
}

func (d *diagnostics) add(r string) {
	if len(d.reasons) >= maxDiagnostics {
		return
	}
	r = truncateDiagnostic(r)
	if slices.Contains(d.reasons, r) {
		return
	}
	grp := diagnosticGroup(r)
	if d.groups[grp] >= maxDiagnosticsPerGroup {
		return
	}
	if d.groups == nil {
		d.groups = map[string]int{}
	}
	d.groups[grp]++
	d.reasons = append(d.reasons, r)
}

func diagnosticGroup(reason string) string {
	kind, rest, ok := strings.Cut(reason, ":")
	if !ok {
		return reason
	}
	switch kind {
	case "unclassified_url", "unclean_url", "self_package_metadata":
		host, _, _ := strings.Cut(rest, "/")
		return kind + ":" + host
	case "disallowed_ecosystem":
		eco, _, _ := strings.Cut(rest, ":")
		return kind + ":" + eco
	case "disallowed_method":
		_, hostPath, _ := strings.Cut(rest, ":")
		host, _, _ := strings.Cut(hostPath, "/")
		return kind + ":" + host
	default:
		return kind
	}
}

func truncateDiagnostic(s string) string {
	if len(s) <= maxDiagnosticBytes {
		return s
	}
	const suffix = "..."
	n := maxDiagnosticBytes - len(suffix)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + suffix
}

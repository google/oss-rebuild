// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package netclassify

import (
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// OCI
var (
	// Standard OCI API
	ociManifestRegex = regexp.MustCompile(`^/v2/(?P<image>(?:[a-zA-Z0-9._-]+/)*[a-zA-Z0-9._-]+)/manifests/(?P<id>[a-zA-Z0-9._:-]+)$`)
	ociBlobRegex     = regexp.MustCompile(`^/v2/(?P<image>(?:[a-zA-Z0-9._-]+/)*[a-zA-Z0-9._-]+)/blobs/(?P<id>[a-z0-9]+:[a-f0-9]+)$`)
	ociCDNBlobRegex  = regexp.MustCompile(`^/v2/blobs/sha256/[a-f0-9]{2}/(?P<digest>[a-f0-9]{64})/data$`)
	quayCDNHostRegex = regexp.MustCompile(`^cdn\d*\.quay\.io$`)
	quayCDNBlobRegex = regexp.MustCompile(`^/sha256/[a-f0-9]{2}/(?P<digest>[a-f0-9]{64})$`)

	alpinePkgPathRegex = regexp.MustCompile(`^/alpine/(?P<tree>[a-z0-9._-]+)/(?P<repo>main|community|testing)/(?P<arch>[a-z0-9_]+)/(?P<package>[a-zA-Z0-9._+-]+)-(?P<version>\d[a-zA-Z0-9._+]*-r\d+)\.apk$`)
	alpineIdxPathRegex = regexp.MustCompile(`^/alpine/[a-z0-9._-]+/(?:main|community|testing)/[a-z0-9_]+/APKINDEX\.tar\.gz$`)
)

// PyPI
var (
	pypiPkgRegex      = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?$`)
	pypiVerRegex      = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
	pypiFilePathRegex = regexp.MustCompile(`^/packages/[a-f0-9]{2}/[a-f0-9]{2}/[a-f0-9]{60}/(?P<file>[A-Za-z0-9._+-]+)$`)
	// https://peps.python.org/pep-0491/#file-name-convention
	pythonWheelRegex = regexp.MustCompile(`^(?P<package>[A-Za-z0-9_.]+)-(?P<version>[A-Za-z0-9_.+]+)(?:-(?P<build>[0-9][A-Za-z0-9_.]*))?-(?P<python>[A-Za-z0-9_.]+)-(?P<abi>[A-Za-z0-9_.]+)-(?P<platform>[A-Za-z0-9_.]+)\.whl$`)
	// https://packaging.python.org/en/latest/discussions/package-formats/
	// TODO: Revisit hyphenated sdist versions (like -post1) if common.
	pythonSourceRegex = regexp.MustCompile(`^(?P<package>[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?)-(?P<version>[0-9][0-9A-Za-z.+]*)\.(?:zip|tar\.gz|tar\.bz2|tar\.xz|tar\.Z|tar)$`)
)

// NPM
var (
	npmNameRegex          = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
	npmVersionRegex       = regexp.MustCompile(`^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)
	npmLegacyVersionRegex = regexp.MustCompile(`^(\d+\.\d+\.\d+)(alpha|beta|dev|pre|rc)(\d*)$`)
	npmVersionOrTagRegex  = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
)

// Maven
var (
	mavenSegRegex     = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
	mavenChecksumExts = []string{".sha1", ".sha256", ".sha512", ".md5", ".asc"}
	sha256HexRegex    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Crates (Rust)
var (
	cratesAPIPathRegex        = regexp.MustCompile(`^/api/v1/crates/(?P<name>[A-Za-z0-9_-]+)(?:/(?P<version>[A-Za-z0-9._+-]+)(?:/(?P<subpath>download|dependencies))?)?$`)
	staticCratesPathRegex     = regexp.MustCompile(`^/crates/(?P<name>[A-Za-z0-9_-]+)/(?P<file>[A-Za-z0-9._+-]+)\.crate$`)
	staticCratesDownloadRegex = regexp.MustCompile(`^/crates/(?P<name>[A-Za-z0-9_-]+)/(?P<version>[A-Za-z0-9._+-]+)/download$`)
	indexCratesPathRegex      = regexp.MustCompile(`^/(?:1/(?P<p1>[A-Za-z0-9_-])|2/(?P<p2>[A-Za-z0-9_-]{2})|3/[A-Za-z0-9_-]/(?P<p3>[A-Za-z0-9_-]{3})|[A-Za-z0-9_-]{2}/[A-Za-z0-9_-]{2}/(?P<p4>[A-Za-z0-9_-]{4,}))$`)
	rawCratesIndexPrefixRegex = regexp.MustCompile(`^/rust-lang/crates\.io-index/[a-f0-9]{40}(?P<rest>/.+)$`)
)

// RubyGems
var (
	rubyGemNameRegex = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// Prefer a dotted version before a bare integer so names like
	// utf-8-validator-1.0.0 do not split at the interior number, and require a
	// letter-leading platform suffix for names like iso-8601-0.1.0.
	rubyGemFileRegexes = []*regexp.Regexp{
		regexp.MustCompile(`^(?P<package>[A-Za-z0-9._-]+?)-(?P<version>\d+(?:\.[0-9A-Za-z]+)+)(?:-(?P<platform>[A-Za-z][0-9A-Za-z._-]*))?$`),
		regexp.MustCompile(`^(?P<package>[A-Za-z0-9._-]+?)-(?P<version>\d+)(?:-(?P<platform>[A-Za-z][0-9A-Za-z._-]*))?$`),
	}
)

// git
var (
	githubSegRegex = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// Standard Git API endpoint patterns
	gitObjectPackRegex = regexp.MustCompile(`^/objects/pack/pack-(?:[a-f0-9]{40}|[a-f0-9]{64})\.(?:idx|pack)$`)
	gitObjectRegex     = regexp.MustCompile(`^/objects/[a-f0-9]{2}/(?:[a-f0-9]{38}|[a-f0-9]{62})$`)
)

// Debian/Ubuntu apt
var (
	debPoolPathRegex = regexp.MustCompile(`^pool/(?:updates/)?[a-z0-9-]+/[a-z0-9.+-]+/[a-z0-9.+-]+/(?P<filename>[A-Za-z0-9.+~_-]+)$`)
	debBinaryRegex   = regexp.MustCompile(`^(?P<package>[a-z0-9][a-z0-9.+-]*)_(?P<version>[A-Za-z0-9.+~-]+)_(?P<arch>[a-z0-9-]+)\.u?deb$`)
	debSourceRegex   = regexp.MustCompile(`^(?P<package>[a-z0-9][a-z0-9.+-]*)_(?P<version>[A-Za-z0-9.+~-]+)\.(?:dsc|orig\.tar\.[a-z0-9]+|debian\.tar\.[a-z0-9]+|diff\.gz|native\.tar\.[a-z0-9]+)$`)
	debMetadataRegex = regexp.MustCompile(`^dists/[A-Za-z0-9._/-]+/(?:InRelease|Release(?:\.gpg)?|Packages(?:\.xz|\.gz|\.bz2)?|Sources(?:\.xz|\.gz)?|Contents[A-Za-z0-9._-]*|Translation[A-Za-z0-9._-]*|by-hash/(?:SHA256|SHA512|SHA1|MD5Sum)/[a-f0-9]+)$`)
)

// Toolchains
var (
	astralPythonReleaseRegex = regexp.MustCompile(`^/github/python-build-standalone/releases/download/[0-9A-Za-z._+-]+/cpython-[0-9A-Za-z._+-]+\.tar\.(?:gz|zst)$`)
	rubyGemsCLITarballRegex  = regexp.MustCompile(`^/rubygems/rubygems-[0-9][0-9A-Za-z._-]*\.tgz$`)
	yarnBerryCLIRegex        = regexp.MustCompile(`^/[0-9A-Za-z._+-]+/packages/yarnpkg-cli/bin/yarn\.js$`)

	rubyBuilderReleaseRegex           = regexp.MustCompile(`^/ruby/ruby-builder/releases/download/(?:j?ruby-[0-9A-Za-z._-]+|toolcache)/j?ruby-[A-Za-z0-9._-]+\.tar\.gz$`)
	pythonBuildStandaloneReleaseRegex = regexp.MustCompile(`^/astral-sh/python-build-standalone/releases/download/[0-9A-Za-z._+-]+/cpython-[0-9A-Za-z._+-]+\.tar\.(?:gz|zst)$`)
	temurinReleaseRegex               = regexp.MustCompile(`^/adoptium/temurin(?:8|11|16|17|18|19|20|21|22|23|24|25|26|27)-binaries/releases/download/[0-9A-Za-z._+-]+/OpenJDK[0-9]+U?-(?:jdk|jre)_[0-9A-Za-z._-]+\.(?:tar\.gz|zip)$`)
	adoptOpenJDKReleaseRegex          = regexp.MustCompile(`^/AdoptOpenJDK/openjdk(?:8|9|10|11|12|13|14|15|16)-binaries/releases/download/[0-9A-Za-z._+-]+/OpenJDK[0-9]+U?-(?:jdk|jre)_[0-9A-Za-z._-]+\.(?:tar\.gz|zip)$`)
	gradleDistReleaseRegex            = regexp.MustCompile(`^/gradle/gradle-distributions/releases/download/[0-9A-Za-z._+-]+/gradle-[0-9A-Za-z._-]+\.zip$`)
	toolchainReleaseAssetRegex        = regexp.MustCompile(`^/github-production-release-asset/(?P<id>[0-9]+)/[A-Za-z0-9._-]+$`)
	// GitHub repository IDs for official toolchain release assets mapped to their
	// language ecosystem. CDN paths use opaque asset IDs, so matching is scoped
	// to the repository while the initial github.com request filters by filename.
	toolchainReleaseAssetEcosystem = map[string]string{
		"162334160":  "pypi",     // astral-sh/python-build-standalone
		"231106057":  "rubygems", // ruby/ruby-builder
		"696192900":  "maven",    // gradle/gradle-distributions
		"140418865":  "maven",    // AdoptOpenJDK/openjdk8-binaries
		"140418933":  "maven",    // AdoptOpenJDK/openjdk9-binaries
		"140418978":  "maven",    // AdoptOpenJDK/openjdk10-binaries
		"140419044":  "maven",    // AdoptOpenJDK/openjdk11-binaries
		"172940752":  "maven",    // AdoptOpenJDK/openjdk12-binaries
		"194880173":  "maven",    // AdoptOpenJDK/openjdk13-binaries
		"233878254":  "maven",    // AdoptOpenJDK/openjdk14-binaries
		"233878865":  "maven",    // AdoptOpenJDK/openjdk15-binaries
		"271810455":  "maven",    // AdoptOpenJDK/openjdk16-binaries
		"372924428":  "maven",    // adoptium/temurin8-binaries
		"372924883":  "maven",    // adoptium/temurin11-binaries
		"372925054":  "maven",    // adoptium/temurin16-binaries
		"372925194":  "maven",    // adoptium/temurin17-binaries
		"376085653":  "maven",    // adoptium/temurin18-binaries
		"437830137":  "maven",    // adoptium/temurin19-binaries
		"511033637":  "maven",    // adoptium/temurin20-binaries
		"602574963":  "maven",    // adoptium/temurin21-binaries
		"677419466":  "maven",    // adoptium/temurin22-binaries
		"730108868":  "maven",    // adoptium/temurin23-binaries
		"816881012":  "maven",    // adoptium/temurin24-binaries
		"901810329":  "maven",    // adoptium/temurin25-binaries
		"1037202110": "maven",    // adoptium/temurin26-binaries
		"1128371582": "maven",    // adoptium/temurin27-binaries
	}
)

// misc
var (
	// pathEscapeReplacer decodes the only non-delimiter percent escapes seen in
	// legitimate package and toolchain paths (apt and release asset URLs).
	pathEscapeReplacer = strings.NewReplacer(
		"%2b", "+", "%2B", "+",
		"%7e", "~", "%7E", "~",
	)
)

var (
	ErrSkipped      = errors.New("URL skipped")
	ErrUnclassified = errors.New("no known classifier")
	ErrUnclean      = errors.New("unclean request")
)

// Kind categorizes a recognized network resource.
type Kind string

const (
	KindArtifact  Kind = "artifact"
	KindMetadata  Kind = "metadata"
	KindAuth      Kind = "auth"
	KindGit       Kind = "git"
	KindToolchain Kind = "toolchain"
)

// Resource describes a request recognized by ClassifyRequest.
type Resource struct {
	Kind      Kind
	Host      string
	Ecosystem string
	Package   string
	Version   string
	Repo      string // "owner/repo" for git endpoints (KindGit and KindMetadata)
	PURL      string
}

// ClassifyRequest classifies an HTTP request from its scheme, port-free
// lowercase host, and escaped wire path using an exact host switch. Both
// "http" and "https" are accepted, so callers enforcing transport policy
// must check scheme themselves.
//
// It returns ErrUnclean for malformed schemes, hosts, or paths (including
// ports, trailing dots, uppercase hosts, dot segments, repeated slashes, and
// disallowed percent escapes), and ErrUnclassified for unknown hosts or
// unrecognized endpoints.
func ClassifyRequest(scheme, host, rawPath string) (Resource, error) {
	if scheme != "http" && scheme != "https" {
		return Resource{}, ErrUnclean
	}
	if !isValidHost(host) {
		return Resource{}, ErrUnclean
	}
	if host == "registry.npmjs.org" || host == "registry.yarnpkg.com" {
		rawPath = normalizeNPMScopedSlash(rawPath)
	}
	p, ok := CleanPath(rawPath)
	if !ok {
		return Resource{}, ErrUnclean
	}
	switch host {
	case "registry-1.docker.io", "mirror.gcr.io", "quay.io":
		return classifyOCI(host, p, "")
	case "production.cloudflare.docker.com", "production.cloudfront.docker.com":
		return classifyOCI(host, p, "/registry-v2/docker/registry")
	case "auth.docker.io":
		if p == "/token" {
			return Resource{Kind: KindAuth, Host: host, Ecosystem: "docker"}, nil
		}
		return Resource{}, ErrUnclassified
	case "dl-cdn.alpinelinux.org":
		return classifyAlpine(host, p)
	case "pypi.org":
		return classifyPyPIAPI(host, p)
	case "files.pythonhosted.org":
		return classifyPyPIFiles(host, p)
	case "registry.npmjs.org", "registry.yarnpkg.com":
		return classifyNPM(host, p)
	case "crates.io":
		return classifyCratesAPI(host, p)
	case "static.crates.io":
		return classifyStaticCrates(host, p)
	case "index.crates.io":
		return classifyIndexCrates(host, p)
	case "repo1.maven.org", "repo.maven.apache.org":
		return classifyMaven(host, p, "/maven2/")
	case "plugins.gradle.org":
		return classifyMaven(host, p, "/m2/")
	case "plugins-artifacts.gradle.org":
		return classifyGradlePluginArtifact(host, p)
	case "rubygems.org", "index.rubygems.org", "api.rubygems.org":
		return classifyRubyGems(host, p)
	case "deb.debian.org":
		return classifyDeb(host, p, "debian", "/debian/", "/debian-security/")
	case "security.debian.org":
		return classifyDeb(host, p, "debian", "/debian-security/")
	case "archive.ubuntu.com", "security.ubuntu.com":
		return classifyDeb(host, p, "ubuntu", "/ubuntu/")
	case "github.com":
		if eco, ok := githubToolchainEcosystem(p); ok {
			return Resource{Kind: KindToolchain, Host: host, Ecosystem: eco}, nil
		}
		return classifyGitHub(host, p)
	case "api.github.com":
		// Match only branch refs because GitHub resolves fork commits by SHA.
		if p == "/repos/rust-lang/crates.io-index/commits/HEAD" || p == "/repos/rust-lang/crates.io-index/commits/master" {
			return Resource{Kind: KindMetadata, Host: host, Ecosystem: "cargo"}, nil
		}
		return Resource{}, ErrUnclassified
	case "raw.githubusercontent.com":
		if m := rawCratesIndexPrefixRegex.FindStringSubmatch(p); m != nil {
			return classifyIndexCrates(host, m[rawCratesIndexPrefixRegex.SubexpIndex("rest")])
		}
		return Resource{}, ErrUnclassified
	case "release-assets.githubusercontent.com":
		if m := toolchainReleaseAssetRegex.FindStringSubmatch(p); m != nil {
			if eco, ok := toolchainReleaseAssetEcosystem[m[toolchainReleaseAssetRegex.SubexpIndex("id")]]; ok {
				return Resource{Kind: KindToolchain, Host: host, Ecosystem: eco}, nil
			}
		}
		return Resource{}, ErrUnclassified
	default:
		if quayCDNHostRegex.MatchString(host) {
			if m := quayCDNBlobRegex.FindStringSubmatch(p); m != nil {
				digest := "sha256:" + m[quayCDNBlobRegex.SubexpIndex("digest")]
				return Resource{Kind: KindArtifact, Host: host, Ecosystem: "docker-blob", Version: digest}, nil
			}
			return Resource{}, ErrUnclassified
		}
		return classifyToolchain(host, p)
	}
}

// ClassifyURL parses rawURL and returns the package URL for downloadable
// dependencies, ErrSkipped for recognized metadata, auth, and toolchain
// endpoints, and the underlying ClassifyRequest error otherwise. Query strings
// are ignored.
func ClassifyURL(rawURL string) (string, error) {
	if strings.Contains(rawURL, "#") {
		return "", ErrUnclean
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.User != nil {
		return "", ErrUnclean
	}
	if u.Host == "" {
		return "", ErrUnclassified
	}
	res, err := ClassifyRequest(u.Scheme, u.Host, cmp.Or(u.EscapedPath(), "/"))
	if err != nil {
		return "", err
	}
	switch res.Kind {
	case KindArtifact, KindGit:
		if res.PURL != "" {
			return res.PURL, nil
		}
		return "", ErrSkipped
	case KindMetadata, KindAuth, KindToolchain:
		return "", ErrSkipped
	default:
		return "", ErrUnclassified
	}
}

// CleanPath validates an escaped HTTP request path and decodes the allowed
// %2b and %7e escapes in a single pass. It requires a leading slash, rejects
// repeated slashes and dot segments, and allows only [A-Za-z0-9._~:/@+-].
func CleanPath(rawPath string) (string, bool) {
	if !strings.HasPrefix(rawPath, "/") {
		return "", false
	}
	p := rawPath
	if strings.IndexByte(p, '%') >= 0 {
		p = pathEscapeReplacer.Replace(p)
	}
	if strings.Contains(p, "//") {
		return "", false
	}
	for i := range len(p) {
		if !isAllowedPathByte(p[i]) {
			return "", false
		}
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "." || seg == ".." {
			return "", false
		}
	}
	return p, true
}

func isAllowedPathByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '.' || b == '_' || b == '~' || b == ':' || b == '/' || b == '@' || b == '+' || b == '-'
}

func isValidHost(host string) bool {
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return false
	}
	for i := range len(host) {
		b := host[i]
		if !((b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '.' || b == '-') {
			return false
		}
	}
	return true
}

func classifyOCI(host, p, prefix string) (Resource, error) {
	if prefix != "" {
		var ok bool
		if p, ok = strings.CutPrefix(p, prefix); !ok {
			return Resource{}, ErrUnclassified
		}
	}
	if prefix == "" && (p == "/v2" || p == "/v2/" || (host == "quay.io" && p == "/v2/auth")) {
		return Resource{Kind: KindAuth, Host: host, Ecosystem: "docker"}, nil
	}
	if m := ociManifestRegex.FindStringSubmatch(p); m != nil {
		image, id := m[ociManifestRegex.SubexpIndex("image")], m[ociManifestRegex.SubexpIndex("id")]
		return Resource{
			Kind:      KindArtifact,
			Host:      host,
			Ecosystem: "docker",
			Package:   image,
			Version:   id,
			PURL:      fmt.Sprintf("pkg:docker/%s@%s", image, id),
		}, nil
	}
	if m := ociBlobRegex.FindStringSubmatch(p); m != nil {
		image, id := m[ociBlobRegex.SubexpIndex("image")], m[ociBlobRegex.SubexpIndex("id")]
		return Resource{
			Kind:      KindArtifact,
			Host:      host,
			Ecosystem: "docker-blob",
			Package:   image,
			Version:   id,
			PURL:      fmt.Sprintf("pkg:docker-blob/%s@%s", image, id),
		}, nil
	}
	if prefix != "" {
		if m := ociCDNBlobRegex.FindStringSubmatch(p); m != nil {
			digest := "sha256:" + m[ociCDNBlobRegex.SubexpIndex("digest")]
			return Resource{
				Kind:      KindArtifact,
				Host:      host,
				Ecosystem: "docker-blob",
				Version:   digest,
			}, nil
		}
	}
	return Resource{}, ErrUnclassified
}

func classifyAlpine(host, p string) (Resource, error) {
	if alpineIdxPathRegex.MatchString(p) {
		return Resource{Kind: KindMetadata, Host: host, Ecosystem: "alpine"}, nil
	}
	if m := alpinePkgPathRegex.FindStringSubmatch(p); m != nil {
		pkg := m[alpinePkgPathRegex.SubexpIndex("package")]
		ver := m[alpinePkgPathRegex.SubexpIndex("version")]
		return Resource{
			Kind:      KindArtifact,
			Host:      host,
			Ecosystem: "alpine",
			Package:   pkg,
			Version:   ver,
			PURL:      fmt.Sprintf("pkg:alpine/%s@%s", pkg, ver),
		}, nil
	}
	return Resource{}, ErrUnclassified
}

func classifyPyPIAPI(host, p string) (Resource, error) {
	if p == "/simple" || p == "/simple/" {
		return Resource{Kind: KindMetadata, Host: host, Ecosystem: "pypi"}, nil
	}
	if rest, ok := strings.CutPrefix(p, "/simple/"); ok {
		pkg := strings.TrimSuffix(rest, "/")
		if pypiPkgRegex.MatchString(pkg) {
			return Resource{Kind: KindMetadata, Host: host, Ecosystem: "pypi", Package: pkg}, nil
		}
	}
	if rest, ok := strings.CutPrefix(p, "/pypi/"); ok {
		parts := strings.Split(rest, "/")
		if len(parts) == 2 && pypiPkgRegex.MatchString(parts[0]) && parts[1] == "json" {
			return Resource{Kind: KindMetadata, Host: host, Ecosystem: "pypi", Package: parts[0]}, nil
		}
		if len(parts) == 3 && pypiPkgRegex.MatchString(parts[0]) && pypiVerRegex.MatchString(parts[1]) && parts[2] == "json" {
			return Resource{Kind: KindMetadata, Host: host, Ecosystem: "pypi", Package: parts[0], Version: parts[1]}, nil
		}
	}
	return Resource{}, ErrUnclassified
}

func classifyPyPIFiles(host, p string) (Resource, error) {
	m := pypiFilePathRegex.FindStringSubmatch(p)
	if m == nil {
		return Resource{}, ErrUnclassified
	}
	fname := m[pypiFilePathRegex.SubexpIndex("file")]
	if stem, ok := strings.CutSuffix(fname, ".metadata"); ok {
		pkg, ver, err := parsePyPIFile(stem)
		if err != nil {
			return Resource{}, err
		}
		return Resource{Kind: KindMetadata, Host: host, Ecosystem: "pypi", Package: pkg, Version: ver}, nil
	}
	pkg, ver, err := parsePyPIFile(fname)
	if err != nil {
		return Resource{}, err
	}
	// NOTE: Case and hyphens may differ from PyPI.
	// TODO: Add file name to pURL.
	return Resource{
		Kind:      KindArtifact,
		Host:      host,
		Ecosystem: "pypi",
		Package:   pkg,
		Version:   ver,
		PURL:      fmt.Sprintf("pkg:pypi/%s@%s", pkg, ver),
	}, nil
}

func parsePyPIFile(fname string) (string, string, error) {
	switch {
	case strings.HasSuffix(fname, ".egg"):
		return "", "", ErrUnclassified // TODO: Revisit support if this is observed to be sufficiently common.
	case strings.HasSuffix(fname, ".whl"):
		m := pythonWheelRegex.FindStringSubmatch(fname)
		if m == nil {
			return "", "", ErrUnclassified
		}
		return m[pythonWheelRegex.SubexpIndex("package")], m[pythonWheelRegex.SubexpIndex("version")], nil
	default:
		m := pythonSourceRegex.FindStringSubmatch(fname)
		if m == nil {
			return "", "", ErrUnclassified
		}
		return m[pythonSourceRegex.SubexpIndex("package")], m[pythonSourceRegex.SubexpIndex("version")], nil
	}
}

// normalizeNPMScopedSlash decodes a single %2f or %2F separating an npm scope
// from its package name, leaving remaining percent escapes to CleanPath.
func normalizeNPMScopedSlash(rawPath string) string {
	prefix := "/"
	rest, ok := strings.CutPrefix(rawPath, "/-/npm/v1/attestations/")
	if ok {
		prefix = "/-/npm/v1/attestations/"
	} else if rest, ok = strings.CutPrefix(rawPath, "/"); !ok {
		return rawPath
	}
	if !strings.HasPrefix(rest, "@") {
		return rawPath
	}
	head, tail, hasSlash := strings.Cut(rest, "/")
	limit := len(head)
	if at := strings.IndexByte(head[1:], '@'); at >= 0 {
		limit = 1 + at
	}
	idx := strings.Index(head[:limit], "%2f")
	if upper := strings.Index(head[:limit], "%2F"); upper >= 0 && (idx < 0 || upper < idx) {
		idx = upper
	}
	if idx <= 1 {
		return rawPath
	}
	decoded := prefix + head[:idx] + "/" + head[idx+3:]
	if hasSlash {
		decoded += "/" + tail
	}
	return decoded
}

func classifyNPM(host, p string) (Resource, error) {
	trimmed := strings.TrimPrefix(p, "/")
	trimmed = strings.TrimSuffix(trimmed, "/")
	if trimmed == "" {
		return Resource{}, ErrUnclassified
	}
	switch trimmed {
	case "-/npm/v1/security/advisories/bulk", "-/npm/v1/security/audits", "-/npm/v1/security/audits/quick":
		return Resource{Kind: KindMetadata, Host: host, Ecosystem: "npm"}, nil
	}
	if rest, ok := strings.CutPrefix(trimmed, "-/npm/v1/attestations/"); ok {
		return classifyNPMAttestation(host, rest)
	}
	segs := strings.Split(trimmed, "/")
	var pkg, unscoped string
	var rest []string
	if scope, ok := strings.CutPrefix(segs[0], "@"); ok {
		if len(segs) < 2 || scope == "-" || segs[1] == "-" || !npmNameRegex.MatchString(scope) || !npmNameRegex.MatchString(segs[1]) {
			return Resource{}, ErrUnclassified
		}
		pkg = segs[0] + "/" + segs[1]
		unscoped = segs[1]
		rest = segs[2:]
	} else {
		if segs[0] == "-" || !npmNameRegex.MatchString(segs[0]) {
			return Resource{}, ErrUnclassified
		}
		pkg = segs[0]
		unscoped = segs[0]
		rest = segs[1:]
	}
	switch len(rest) {
	case 0:
		return Resource{Kind: KindMetadata, Host: host, Ecosystem: "npm", Package: pkg}, nil
	case 1:
		if rest[0] == "-" || !npmVersionOrTagRegex.MatchString(rest[0]) {
			return Resource{}, ErrUnclassified
		}
		return Resource{Kind: KindMetadata, Host: host, Ecosystem: "npm", Package: pkg, Version: rest[0]}, nil
	case 2:
		tarball, ok := strings.CutSuffix(rest[1], ".tgz")
		if strings.HasSuffix(p, "/") || rest[0] != "-" || !ok {
			return Resource{}, ErrUnclassified
		}
		ver, ok := strings.CutPrefix(tarball, unscoped+"-")
		if !ok {
			return Resource{}, ErrUnclassified
		}
		if !npmVersionRegex.MatchString(ver) {
			m := npmLegacyVersionRegex.FindStringSubmatch(ver)
			if m == nil {
				return Resource{}, ErrUnclassified
			}
			ver = fmt.Sprintf("%s-%s%s", m[1], m[2], m[3])
		}
		return Resource{
			Kind:      KindArtifact,
			Host:      host,
			Ecosystem: "npm",
			Package:   pkg,
			Version:   ver,
			PURL:      fmt.Sprintf("pkg:npm/%s@%s", pkg, ver),
		}, nil
	default:
		return Resource{}, ErrUnclassified
	}
}

func classifyNPMAttestation(host, rest string) (Resource, error) {
	at := strings.LastIndexByte(rest, '@')
	if at <= 0 || at == len(rest)-1 {
		return Resource{}, ErrUnclassified
	}
	pkg, ver := rest[:at], rest[at+1:]
	if !npmVersionRegex.MatchString(ver) {
		return Resource{}, ErrUnclassified
	}
	if scoped, ok := strings.CutPrefix(pkg, "@"); ok {
		scope, name, ok := strings.Cut(scoped, "/")
		if !ok || !npmNameRegex.MatchString(scope) || !npmNameRegex.MatchString(name) {
			return Resource{}, ErrUnclassified
		}
	} else if pkg == "-" || !npmNameRegex.MatchString(pkg) {
		return Resource{}, ErrUnclassified
	}
	return Resource{Kind: KindMetadata, Host: host, Ecosystem: "npm", Package: pkg, Version: ver}, nil
}

func classifyCratesAPI(host, p string) (Resource, error) {
	m := cratesAPIPathRegex.FindStringSubmatch(p)
	if m == nil {
		return Resource{}, ErrUnclassified
	}
	name := m[cratesAPIPathRegex.SubexpIndex("name")]
	ver := m[cratesAPIPathRegex.SubexpIndex("version")]
	sub := m[cratesAPIPathRegex.SubexpIndex("subpath")]
	if ver != "" && sub == "download" {
		return Resource{
			Kind:      KindArtifact,
			Host:      host,
			Ecosystem: "cargo",
			Package:   name,
			Version:   ver,
			PURL:      fmt.Sprintf("pkg:cargo/%s@%s", name, ver),
		}, nil
	}
	return Resource{Kind: KindMetadata, Host: host, Ecosystem: "cargo", Package: name, Version: ver}, nil
}

func classifyStaticCrates(host, p string) (Resource, error) {
	if m := staticCratesDownloadRegex.FindStringSubmatch(p); m != nil {
		name := m[staticCratesDownloadRegex.SubexpIndex("name")]
		ver := m[staticCratesDownloadRegex.SubexpIndex("version")]
		return Resource{
			Kind:      KindArtifact,
			Host:      host,
			Ecosystem: "cargo",
			Package:   name,
			Version:   ver,
			PURL:      fmt.Sprintf("pkg:cargo/%s@%s", name, ver),
		}, nil
	}
	m := staticCratesPathRegex.FindStringSubmatch(p)
	if m == nil {
		return Resource{}, ErrUnclassified
	}
	name := m[staticCratesPathRegex.SubexpIndex("name")]
	file := m[staticCratesPathRegex.SubexpIndex("file")]
	ver, ok := strings.CutPrefix(file, name+"-")
	if !ok || ver == "" {
		return Resource{}, ErrUnclassified
	}
	return Resource{
		Kind:      KindArtifact,
		Host:      host,
		Ecosystem: "cargo",
		Package:   name,
		Version:   ver,
		PURL:      fmt.Sprintf("pkg:cargo/%s@%s", name, ver),
	}, nil
}

func classifyIndexCrates(host, p string) (Resource, error) {
	if p == "/config.json" {
		return Resource{Kind: KindMetadata, Host: host, Ecosystem: "cargo"}, nil
	}
	if m := indexCratesPathRegex.FindStringSubmatch(p); m != nil {
		for _, k := range []string{"p1", "p2", "p3", "p4"} {
			if pkg := m[indexCratesPathRegex.SubexpIndex(k)]; pkg != "" {
				return Resource{Kind: KindMetadata, Host: host, Ecosystem: "cargo", Package: pkg}, nil
			}
		}
	}
	return Resource{}, ErrUnclassified
}

func classifyMaven(host, p, prefix string) (Resource, error) {
	rest, ok := strings.CutPrefix(p, prefix)
	if !ok || rest == "" {
		return Resource{}, ErrUnclassified
	}
	segs := strings.Split(rest, "/")
	for _, s := range segs {
		if !mavenSegRegex.MatchString(s) {
			return Resource{}, ErrUnclassified
		}
	}
	last := segs[len(segs)-1]
	if isMavenMetadataFile(last) {
		if len(segs) < 3 {
			return Resource{}, ErrUnclassified
		}
		coords := segs[:len(segs)-1]
		var version string
		if strings.HasSuffix(coords[len(coords)-1], "-SNAPSHOT") {
			if len(coords) < 3 {
				return Resource{}, ErrUnclassified
			}
			version = coords[len(coords)-1]
			coords = coords[:len(coords)-1]
		}
		// NOTE: Group-level plugin metadata shares this path shape, so its last
		// segment is placed in the artifact position.
		group := strings.Join(coords[:len(coords)-1], ".")
		artifact := coords[len(coords)-1]
		return Resource{
			Kind:      KindMetadata,
			Host:      host,
			Ecosystem: "maven",
			Package:   group + ":" + artifact,
			Version:   version,
		}, nil
	}
	// Require at least one group segment plus artifact, version, and filename.
	if len(segs) < 4 {
		return Resource{}, ErrUnclassified
	}
	group := strings.Join(segs[:len(segs)-3], ".")
	artifact := segs[len(segs)-3]
	version := segs[len(segs)-2]
	return mavenResource(host, group, artifact, version, last)
}

func isMavenMetadataFile(name string) bool {
	suffix, ok := strings.CutPrefix(name, "maven-metadata.xml")
	return ok && (suffix == "" || slices.Contains(mavenChecksumExts, suffix))
}

func classifyGradlePluginArtifact(host, p string) (Resource, error) {
	rest, ok := strings.CutPrefix(p, "/")
	if !ok || rest == "" {
		return Resource{}, ErrUnclassified
	}
	segs := strings.Split(rest, "/")
	if len(segs) != 5 {
		return Resource{}, ErrUnclassified
	}
	for _, s := range segs {
		if !mavenSegRegex.MatchString(s) {
			return Resource{}, ErrUnclassified
		}
	}
	if !sha256HexRegex.MatchString(segs[3]) {
		return Resource{}, ErrUnclassified
	}
	return mavenResource(host, segs[0], segs[1], segs[2], segs[4])
}

func mavenResource(host, group, artifact, version, filename string) (Resource, error) {
	rest, ok := strings.CutPrefix(filename, artifact+"-"+version)
	if !ok || (!strings.HasPrefix(rest, ".") && !strings.HasPrefix(rest, "-")) {
		return Resource{}, ErrUnclassified
	}
	res := Resource{
		Kind:      KindArtifact,
		Host:      host,
		Ecosystem: "maven",
		Package:   group + ":" + artifact,
		Version:   version,
	}
	for _, ext := range mavenChecksumExts {
		if strings.HasSuffix(filename, ext) {
			res.Kind = KindMetadata
			return res, nil
		}
	}
	res.PURL = fmt.Sprintf("pkg:maven/%s/%s@%s", group, artifact, version)
	return res, nil
}

func classifyRubyGems(host, p string) (Resource, error) {
	// 4.8 is Ruby's Marshal format version, fixed since Ruby 1.8.
	switch p {
	case "/", "/versions", "/names", "/specs.4.8.gz", "/latest_specs.4.8.gz", "/prerelease_specs.4.8.gz", "/api/v1/dependencies":
		return Resource{Kind: KindMetadata, Host: host, Ecosystem: "rubygems"}, nil
	}
	if rest, ok := strings.CutPrefix(p, "/info/"); ok && rubyGemNameRegex.MatchString(rest) {
		return Resource{Kind: KindMetadata, Host: host, Ecosystem: "rubygems", Package: rest}, nil
	}
	if rest, ok := strings.CutPrefix(p, "/quick/Marshal.4.8/"); ok {
		stem, ok := strings.CutSuffix(rest, ".gemspec.rz")
		if !ok {
			return Resource{}, ErrUnclassified
		}
		pkg, ver, _, ok := parseRubyGemFile(stem)
		if !ok {
			return Resource{}, ErrUnclassified
		}
		return Resource{
			Kind:      KindMetadata,
			Host:      host,
			Ecosystem: "rubygems",
			Package:   pkg,
			Version:   ver,
		}, nil
	}
	for _, apiPrefix := range []string{"/api/v1/gems/", "/api/v1/versions/"} {
		if rest, ok := strings.CutPrefix(p, apiPrefix); ok {
			pkg, ok := strings.CutSuffix(rest, ".json")
			if ok && rubyGemNameRegex.MatchString(pkg) && pkg != "." && pkg != ".." {
				return Resource{Kind: KindMetadata, Host: host, Ecosystem: "rubygems", Package: pkg}, nil
			}
			return Resource{}, ErrUnclassified
		}
	}
	for _, dlPrefix := range []string{"/downloads/", "/gems/"} {
		if rest, ok := strings.CutPrefix(p, dlPrefix); ok {
			stem, ok := strings.CutSuffix(rest, ".gem")
			if !ok {
				return Resource{}, ErrUnclassified
			}
			pkg, ver, plat, ok := parseRubyGemFile(stem)
			if !ok {
				return Resource{}, ErrUnclassified
			}
			purl := fmt.Sprintf("pkg:gem/%s@%s", pkg, ver)
			if plat != "" && plat != "ruby" {
				purl += "?platform=" + plat
			}
			return Resource{
				Kind:      KindArtifact,
				Host:      host,
				Ecosystem: "rubygems",
				Package:   pkg,
				Version:   ver,
				PURL:      purl,
			}, nil
		}
	}
	if host == "rubygems.org" && rubyGemsCLITarballRegex.MatchString(p) {
		return Resource{Kind: KindToolchain, Host: host, Ecosystem: "rubygems"}, nil
	}
	return Resource{}, ErrUnclassified
}

func parseRubyGemFile(stem string) (pkg, ver, plat string, ok bool) {
	for _, re := range rubyGemFileRegexes {
		if m := re.FindStringSubmatch(stem); m != nil {
			return m[re.SubexpIndex("package")], m[re.SubexpIndex("version")], m[re.SubexpIndex("platform")], true
		}
	}
	return "", "", "", false
}

func classifyDeb(host, p, distro string, prefixes ...string) (Resource, error) {
	var rest string
	matched := false
	for _, prefix := range prefixes {
		if r, ok := strings.CutPrefix(p, prefix); ok {
			rest = r
			matched = true
			break
		}
	}
	if !matched {
		return Resource{}, ErrUnclassified
	}
	if debMetadataRegex.MatchString(rest) {
		return Resource{Kind: KindMetadata, Host: host, Ecosystem: "deb"}, nil
	}
	m := debPoolPathRegex.FindStringSubmatch(rest)
	if m == nil {
		return Resource{}, ErrUnclassified
	}
	filename := m[debPoolPathRegex.SubexpIndex("filename")]
	// Try binary .deb first, then source file patterns.
	if bm := debBinaryRegex.FindStringSubmatch(filename); bm != nil {
		pkg := bm[debBinaryRegex.SubexpIndex("package")]
		ver := bm[debBinaryRegex.SubexpIndex("version")]
		return Resource{
			Kind:      KindArtifact,
			Host:      host,
			Ecosystem: "deb",
			Package:   pkg,
			Version:   ver,
			PURL:      fmt.Sprintf("pkg:deb/%s/%s@%s", distro, pkg, ver),
		}, nil
	}
	if sm := debSourceRegex.FindStringSubmatch(filename); sm != nil {
		pkg := sm[debSourceRegex.SubexpIndex("package")]
		ver := sm[debSourceRegex.SubexpIndex("version")]
		return Resource{
			Kind:      KindArtifact,
			Host:      host,
			Ecosystem: "deb",
			Package:   pkg,
			Version:   ver,
			PURL:      fmt.Sprintf("pkg:deb/%s/%s@%s", distro, pkg, ver),
		}, nil
	}
	return Resource{}, ErrUnclassified
}

func classifyGitHub(host, p string) (Resource, error) {
	trimmed := strings.TrimPrefix(p, "/")
	segs := strings.SplitN(trimmed, "/", 3)
	if len(segs) < 3 {
		return Resource{}, ErrUnclassified
	}
	owner := segs[0]
	repoName := strings.TrimSuffix(segs[1], ".git")
	if !githubSegRegex.MatchString(owner) || !githubSegRegex.MatchString(repoName) || repoName == "." || repoName == ".." {
		return Resource{}, ErrUnclassified
	}
	repo := owner + "/" + repoName
	part := "/" + segs[2]
	switch {
	case part == "/info/refs", part == "/HEAD", part == "/objects/info/packs", part == "/objects/info/alternates":
		return Resource{Kind: KindMetadata, Host: host, Ecosystem: "github", Repo: repo}, nil
	case part == "/git-upload-pack", gitObjectRegex.MatchString(part), gitObjectPackRegex.MatchString(part):
		// TODO: Change from github when other supported hosts.
		return Resource{
			Kind:      KindGit,
			Host:      host,
			Ecosystem: "github",
			Repo:      repo,
			PURL:      fmt.Sprintf("pkg:github/%s", repo),
		}, nil
	default:
		return Resource{}, ErrUnclassified
	}
}

func githubToolchainEcosystem(p string) (string, bool) {
	switch {
	case rubyBuilderReleaseRegex.MatchString(p):
		return "rubygems", true
	case pythonBuildStandaloneReleaseRegex.MatchString(p):
		return "pypi", true
	case temurinReleaseRegex.MatchString(p), adoptOpenJDKReleaseRegex.MatchString(p), gradleDistReleaseRegex.MatchString(p):
		return "maven", true
	default:
		return "", false
	}
}

func classifyToolchain(host, p string) (Resource, error) {
	var eco string
	switch host {
	case "unofficial-builds.nodejs.org":
		if strings.HasPrefix(p, "/download/release/") {
			eco = "npm"
		}
	case "nodejs.org":
		if strings.HasPrefix(p, "/dist/") || strings.HasPrefix(p, "/download/") {
			eco = "npm"
		}
	case "repo.yarnpkg.com":
		if yarnBerryCLIRegex.MatchString(p) {
			eco = "npm"
		}
	case "static.rust-lang.org":
		if strings.HasPrefix(p, "/dist/") || strings.HasPrefix(p, "/rustup/") || strings.HasPrefix(p, "/cargo-dist/") {
			eco = "cargo"
		}
	case "sh.rustup.rs":
		if p == "/" {
			eco = "cargo"
		}
	case "services.gradle.org":
		if strings.HasPrefix(p, "/distributions/") || strings.HasPrefix(p, "/versions/") {
			eco = "maven"
		}
	case "www.python.org", "python.org":
		if strings.HasPrefix(p, "/ftp/python/") {
			eco = "pypi"
		}
	case "releases.astral.sh":
		if astralPythonReleaseRegex.MatchString(p) {
			eco = "pypi"
		}
	}
	if eco == "" {
		return Resource{}, ErrUnclassified
	}
	return Resource{Kind: KindToolchain, Host: host, Ecosystem: eco}, nil
}

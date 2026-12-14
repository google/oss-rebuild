// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package netclassify

import (
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestClassifyURL(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		want    string
		wantErr error
	}{
		// Docker URL tests
		{
			name: "valid docker manifest URL",
			url:  "https://registry-1.docker.io/v2/library/alpine/manifests/3.19",
			want: "pkg:docker/library/alpine@3.19",
		},
		{
			name: "docker manifest with hash",
			url:  "https://registry-1.docker.io/v2/library/alpine/manifests/sha256:ae65dbf8749a7d4527648ccee1fa3deb6bfcae34cbc30fc67aa45c44dcaa90ee",
			want: "pkg:docker/library/alpine@sha256:ae65dbf8749a7d4527648ccee1fa3deb6bfcae34cbc30fc67aa45c44dcaa90ee",
		},
		{
			name: "docker blob",
			url:  "https://registry-1.docker.io/v2/library/alpine/blobs/sha256:ae65dbf8749a7d4527648ccee1fa3deb6bfcae34cbc30fc67aa45c44dcaa90ee",
			want: "pkg:docker-blob/library/alpine@sha256:ae65dbf8749a7d4527648ccee1fa3deb6bfcae34cbc30fc67aa45c44dcaa90ee",
		},
		{
			name:    "unclassified docker blob upload",
			url:     "https://registry-1.docker.io/v2/library/alpine/blobs/uploads",
			wantErr: ErrUnclassified,
		},
		{
			name:    "CloudflareR2WildcardRejected",
			url:     "https://docker-images-prod.deadbeef.r2.cloudflarestorage.com/registry-v2/docker/registry/v2/library/alpine/manifests/3.19",
			wantErr: ErrUnclassified,
		},

		// git URL tests
		{
			name: "valid git URL",
			url:  "https://github.com/foo/bar/git-upload-pack",
			want: "pkg:github/foo/bar",
		},
		{
			name:    "unclassified git URL",
			url:     "https://github.com/foo/bar/git-receive-pack",
			wantErr: ErrUnclassified,
		},

		// Alpine URL tests
		{
			name: "valid alpine package URL",
			url:  "https://dl-cdn.alpinelinux.org/alpine/v3.19/main/x86_64/git-2.43.5-r0.apk",
			want: "pkg:alpine/git@2.43.5-r0",
		},
		{
			name: "alpine community package URL",
			url:  "https://dl-cdn.alpinelinux.org/alpine/v3.19/community/x86_64/some_package-1.0.0-r0.apk",
			want: "pkg:alpine/some_package@1.0.0-r0",
		},
		{
			name:    "invalid alpine URL format",
			url:     "https://dl-cdn.alpinelinux.org/alpine/v3.19/main/x86_64/invalid_format.apk",
			want:    "",
			wantErr: ErrUnclassified,
		},

		// PyPI URL tests
		{
			name: "valid PyPI wheel URL",
			url:  "https://files.pythonhosted.org/packages/84/c2/80633736cd183ee4a62107413def345f7e6e3c01563dbca1417363cf957e/build-1.2.2.post1-py3-none-any.whl",
			want: "pkg:pypi/build@1.2.2.post1",
		},
		{
			name:    "PyPI metadata URL",
			url:     "https://files.pythonhosted.org/packages/84/c2/80633736cd183ee4a62107413def345f7e6e3c01563dbca1417363cf957e/build-1.2.2.post1-py3-none-any.whl.metadata",
			want:    "",
			wantErr: ErrSkipped,
		},
		{
			name:    "PyPI API URL",
			url:     "https://pypi.org/simple/build/",
			want:    "",
			wantErr: ErrSkipped,
		},
		{
			name: "PyPI source distribution URL",
			url:  "https://files.pythonhosted.org/packages/84/c2/80633736cd183ee4a62107413def345f7e6e3c01563dbca1417363cf957e/sample-1.0.0.tar.gz",
			want: "pkg:pypi/sample@1.0.0",
		},
		{
			name:    "invalid PyPI URL",
			url:     "https://files.pythonhosted.org/packages/invalid/format",
			want:    "",
			wantErr: ErrUnclassified,
		},

		// NPM test cases
		{
			name: "npm_download_simple",
			url:  "https://registry.npmjs.org/express/-/express-4.17.1.tgz",
			want: "pkg:npm/express@4.17.1",
		},
		{
			name: "npm_download_scoped",
			url:  "https://registry.npmjs.org/@invisionag/eslint-config-ivx/-/eslint-config-ivx-0.0.2.tgz",
			want: "pkg:npm/@invisionag/eslint-config-ivx@0.0.2",
		},
		{
			name: "npm_download_prerelease",
			url:  "https://registry.npmjs.org/vite/-/vite-5.0.0-beta.0.tgz",
			want: "pkg:npm/vite@5.0.0-beta.0",
		},
		{
			name: "npm_download_scoped_prerelease",
			url:  "https://registry.npmjs.org/@babel/core/-/core-7.0.0-beta.56.tgz",
			want: "pkg:npm/@babel/core@7.0.0-beta.56",
		},
		{
			name: "npm_download_hyphenated_package_prerelease",
			url:  "https://registry.npmjs.org/react-router/-/react-router-7.0.0-pre.0.tgz",
			want: "pkg:npm/react-router@7.0.0-pre.0",
		},
		{
			name: "npm_download_legacy_prerelease",
			url:  "https://registry.npmjs.org/express/-/express-2.0.0rc.tgz",
			want: "pkg:npm/express@2.0.0-rc",
		},
		{
			name: "npm_yarn_download_simple",
			url:  "https://registry.yarnpkg.com/express/-/express-4.17.1.tgz",
			want: "pkg:npm/express@4.17.1",
		},
		{
			name:    "npm_api_scoped",
			url:     "https://registry.npmjs.org/@esbuild/freebsd-arm64/0.21.5",
			wantErr: ErrSkipped,
		},
		{
			name:    "npm_api_simple",
			url:     "https://registry.npmjs.org/express/4.17.1",
			wantErr: ErrSkipped,
		},
		{
			name:    "npm_yarn_api_simple",
			url:     "https://registry.yarnpkg.com/express/4.17.1",
			wantErr: ErrSkipped,
		},

		// Maven test cases
		{
			name: "maven_central_artifact",
			url:  "https://repo1.maven.org/maven2/org/apache/commons/commons-lang3/3.12.0/commons-lang3-3.12.0.jar",
			want: "pkg:maven/org.apache.commons/commons-lang3@3.12.0",
		},
		{
			name: "maven_with_classifier",
			url:  "https://repo1.maven.org/maven2/org/apache/spark/spark-core_2.12/3.1.2/spark-core_2.12-3.1.2-tests.jar",
			want: "pkg:maven/org.apache.spark/spark-core_2.12@3.1.2",
		},
		{
			name: "maven_gradle_plugin_repo_artifact",
			url:  "https://plugins.gradle.org/m2/com/google/protobuf/com.google.protobuf.gradle.plugin/0.9.4/com.google.protobuf.gradle.plugin-0.9.4.pom",
			want: "pkg:maven/com.google.protobuf/com.google.protobuf.gradle.plugin@0.9.4",
		},

		// Crates (Rust) test cases
		{
			name: "crates_download",
			url:  "https://crates.io/api/v1/crates/rand/0.7.2/download",
			want: "pkg:cargo/rand@0.7.2",
		},
		{
			name:    "crates_api_package",
			url:     "https://crates.io/api/v1/crates/rand",
			wantErr: ErrSkipped,
		},
		{
			name:    "crates_api",
			url:     "https://crates.io/api/v1/crates/rand/0.7.2",
			wantErr: ErrSkipped,
		},
		{
			name:    "crates_api_deps",
			url:     "https://crates.io/api/v1/crates/rand/0.7.2/dependencies",
			wantErr: ErrSkipped,
		},

		// Debian/Ubuntu test cases
		{
			name: "debian binary package",
			url:  "http://deb.debian.org/debian/pool/main/z/zlib/zlib1g_1.2.13.dfsg-1_amd64.deb",
			want: "pkg:deb/debian/zlib1g@1.2.13.dfsg-1",
		},
		{
			name: "debian source dsc",
			url:  "https://deb.debian.org/debian/pool/main/x/xz-utils/xz-utils_5.2.4-1.dsc",
			want: "pkg:deb/debian/xz-utils@5.2.4-1",
		},
		{
			name: "debian orig tarball",
			url:  "https://deb.debian.org/debian/pool/main/x/xz-utils/xz-utils_5.2.4.orig.tar.xz",
			want: "pkg:deb/debian/xz-utils@5.2.4",
		},
		{
			name: "debian security pool",
			url:  "http://security.debian.org/debian-security/pool/main/o/openssl/libssl3_3.0.11-1~deb12u2_amd64.deb",
			want: "pkg:deb/debian/libssl3@3.0.11-1~deb12u2",
		},
		{
			name: "ubuntu binary package",
			url:  "http://archive.ubuntu.com/ubuntu/pool/main/z/zlib/zlib1g_1.2.13.dfsg-1ubuntu4_amd64.deb",
			want: "pkg:deb/ubuntu/zlib1g@1.2.13.dfsg-1ubuntu4",
		},
		{
			name:    "debian metadata InRelease",
			url:     "http://deb.debian.org/debian/dists/bookworm/InRelease",
			wantErr: ErrSkipped,
		},
		{
			name:    "debian metadata Packages.xz",
			url:     "http://deb.debian.org/debian/dists/bookworm/main/binary-amd64/Packages.xz",
			wantErr: ErrSkipped,
		},

		// Other cases
		{
			name:    "URLFragmentRejected",
			url:     "https://registry.npmjs.org/lodash/4.17.21#/../left-pad/-/left-pad-1.3.0.tgz",
			wantErr: ErrUnclean,
		},
		{
			name:    "UserinfoRejected",
			url:     "https://user:pass@pypi.org/simple/requests/",
			wantErr: ErrUnclean,
		},
		{
			name:    "EmptyUserinfoRejected",
			url:     "https://@pypi.org/simple/requests/",
			wantErr: ErrUnclean,
		},
		{
			name:    "EmptyPortRejected",
			url:     "https://pypi.org:/simple/requests/",
			wantErr: ErrUnclean,
		},
		{
			name:    "DefaultPortRejected",
			url:     "https://pypi.org:443/simple/requests/",
			wantErr: ErrUnclean,
		},
		{
			name:    "EncodedUnreservedRejected",
			url:     "https://registry.npmjs.org/%6codash/-/lodash-4.17.21.tgz",
			wantErr: ErrUnclean,
		},
		{
			name:    "InvalidPercentEscapeRejected",
			url:     "https://pypi.org/simple/%zz",
			wantErr: ErrUnclean,
		},
		{
			name:    "URLControlCharRejected",
			url:     "https://pypi.org/simple/foo\nbar",
			wantErr: ErrUnclean,
		},
		{
			name:    "HostOnlyUnknownURL",
			url:     "https://example.com",
			wantErr: ErrUnclassified,
		},
		{
			name:    "QueryIgnoredOnKnownEndpoint",
			url:     "https://github.com/foo/bar/info/refs?service=git-upload-pack",
			wantErr: ErrSkipped,
		},
		{
			name:    "ToolchainURLSkipped",
			url:     "https://sh.rustup.rs/",
			wantErr: ErrSkipped,
		},
		{
			name:    "unknown URL",
			url:     "https://example.com/invalid",
			want:    "",
			wantErr: ErrUnclassified,
		},
		{
			name:    "empty URL",
			url:     "",
			want:    "",
			wantErr: ErrUnclassified,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ClassifyURL(tt.url)
			if tt.wantErr != nil {
				if err == nil {
					t.Errorf("ClassifyURL() error = nil, wantErr %v", tt.wantErr)
				} else if !errors.Is(err, tt.wantErr) {
					t.Errorf("ClassifyURL() error = %v, wantErr %v", err, tt.wantErr)
				}
			} else if err != nil {
				t.Errorf("ClassifyURL() unexpected error = %v", err)
			} else if got != tt.want {
				t.Errorf("ClassifyURL() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestParsePyPIFile(t *testing.T) {
	tests := []struct {
		name    string
		fname   string
		wantPkg string
		wantVer string
		wantErr error
	}{
		{
			name:    "ValidWheel",
			fname:   "package-1.0.0-py3-none-any.whl",
			wantPkg: "package",
			wantVer: "1.0.0",
		},
		{
			name:    "EggRejected",
			fname:   "package-1.0.0.egg",
			wantErr: ErrUnclassified,
		},
		{
			name:    "SourceTarGz",
			fname:   "package-1.0.0.tar.gz",
			wantPkg: "package",
			wantVer: "1.0.0",
		},
		{
			name:    "SourceZip",
			fname:   "package-1.0.0.zip",
			wantPkg: "package",
			wantVer: "1.0.0",
		},
		{
			name:    "HyphenatedSource",
			fname:   "scikit-learn-1.3.0.tar.gz",
			wantPkg: "scikit-learn",
			wantVer: "1.3.0",
		},
		{
			name:    "HyphenatedSourceVersionRejected",
			fname:   "docutils-0.15.1-post1.tar.gz",
			wantErr: ErrUnclassified,
		},
		{
			name:    "InvalidWheel",
			fname:   "bad.whl",
			wantErr: ErrUnclassified,
		},
		{
			name:    "InvalidFormat",
			fname:   "invalid-format",
			wantErr: ErrUnclassified,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pkg, ver, err := parsePyPIFile(tt.fname)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("parsePyPIFile(%q) err = %v, want %v", tt.fname, err, tt.wantErr)
			}
			if pkg != tt.wantPkg || ver != tt.wantVer {
				t.Errorf("parsePyPIFile(%q) = (%q, %q), want (%q, %q)", tt.fname, pkg, ver, tt.wantPkg, tt.wantVer)
			}
		})
	}
}

func TestClassifyRequest(t *testing.T) {
	for _, tc := range []struct {
		name    string
		scheme  string
		host    string
		path    string
		want    Resource
		wantErr error
	}{
		{
			name:    "LookalikeGradleHost",
			scheme:  "https",
			host:    "pluginsxgradle.org",
			path:    "/m2/com/foo/bar/1.0/bar-1.0.jar",
			wantErr: ErrUnclassified,
		},
		{
			name:    "MavenDotSegmentTraversal",
			scheme:  "https",
			host:    "repo1.maven.org",
			path:    "/maven2/a/b/1/../../../com/target/art/1.0/art-1.0.jar",
			wantErr: ErrUnclean,
		},
		{
			name:    "EncodedDotSegment",
			scheme:  "https",
			host:    "repo1.maven.org",
			path:    "/maven2/com/%2e%2e/art/1.0/art-1.0.jar",
			wantErr: ErrUnclean,
		},
		{
			name:    "EncodedSlashRejected",
			scheme:  "https",
			host:    "github.com",
			path:    "/owner%2Frepo/info/refs",
			wantErr: ErrUnclean,
		},
		{
			name:    "EncodedNPMPackageRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/%6codash/-/lodash-4.17.21.tgz",
			wantErr: ErrUnclean,
		},
		{
			name:    "EncodedNPMScopeAtRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/%40babel/core",
			wantErr: ErrUnclean,
		},
		{
			name:    "EncodedHashRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/lodash%23/4.17.21",
			wantErr: ErrUnclean,
		},
		{
			name:    "EncodedQuestionMarkRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/lodash%3F/4.17.21",
			wantErr: ErrUnclean,
		},
		{
			name:    "EncodedNullByteRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/lodash%00/4.17.21",
			wantErr: ErrUnclean,
		},
		{
			name:    "DoubleEncodedPlusRejected",
			scheme:  "http",
			host:    "deb.debian.org",
			path:    "/debian/pool/main/g/gcc-14/g%252b%252b_14.2.0-1_amd64.deb",
			wantErr: ErrUnclean,
		},
		{
			name:    "RawQueryRejected",
			scheme:  "https",
			host:    "pypi.org",
			path:    "/simple/requests/?a=1",
			wantErr: ErrUnclean,
		},
		{
			name:    "RawHashRejected",
			scheme:  "https",
			host:    "pypi.org",
			path:    "/simple/requests/#frag",
			wantErr: ErrUnclean,
		},
		{
			name:    "BackslashRejected",
			scheme:  "https",
			host:    "pypi.org",
			path:    `/simple/req\uests/`,
			wantErr: ErrUnclean,
		},
		{
			name:    "SemicolonRejected",
			scheme:  "https",
			host:    "pypi.org",
			path:    "/simple/requests;v=1/",
			wantErr: ErrUnclean,
		},
		{
			name:    "ControlCharRejected",
			scheme:  "https",
			host:    "pypi.org",
			path:    "/simple/req\x00uests/",
			wantErr: ErrUnclean,
		},
		{
			name:    "LeadingDoubleSlashRejected",
			scheme:  "https",
			host:    "pypi.org",
			path:    "//simple/requests/",
			wantErr: ErrUnclean,
		},
		{
			name:    "InteriorDoubleSlashRejected",
			scheme:  "https",
			host:    "pypi.org",
			path:    "/simple//requests/",
			wantErr: ErrUnclean,
		},
		{
			name:    "EmptyPathRejected",
			scheme:  "https",
			host:    "pypi.org",
			path:    "",
			wantErr: ErrUnclean,
		},
		{
			name:    "MissingLeadingSlashRejected",
			scheme:  "https",
			host:    "pypi.org",
			path:    "simple/requests/",
			wantErr: ErrUnclean,
		},
		{
			name:    "TrailingDotHost",
			scheme:  "https",
			host:    "pypi.org.",
			path:    "/simple/requests/",
			wantErr: ErrUnclean,
		},
		{
			name:    "UppercaseHostRejected",
			scheme:  "https",
			host:    "PyPI.org",
			path:    "/simple/requests/",
			wantErr: ErrUnclean,
		},
		{
			name:    "UppercaseSchemeRejected",
			scheme:  "HTTPS",
			host:    "pypi.org",
			path:    "/simple/requests/",
			wantErr: ErrUnclean,
		},
		{
			name:    "NonStandardPort",
			scheme:  "https",
			host:    "pypi.org:8443",
			path:    "/simple/requests/",
			wantErr: ErrUnclean,
		},
		{
			name:    "EmptyPort",
			scheme:  "https",
			host:    "pypi.org:",
			path:    "/simple/requests/",
			wantErr: ErrUnclean,
		},
		{
			name:    "UserinfoInHostRejected",
			scheme:  "https",
			host:    "pypi.org@evil.example",
			path:    "/simple/requests/",
			wantErr: ErrUnclean,
		},
		{
			name:   "PlainHTTPRegistryClassified",
			scheme: "http",
			host:   "pypi.org",
			path:   "/simple/requests/",
			want:   Resource{Kind: KindMetadata, Host: "pypi.org", Ecosystem: "pypi", Package: "requests"},
		},
		{
			name:   "DebianEncodedPlusAndTildeDecoded",
			scheme: "http",
			host:   "deb.debian.org",
			path:   "/debian/pool/main/g/gcc-14/g%2b%2b_14.2.0-1%7edeb13u1_amd64.deb",
			want:   Resource{Kind: KindArtifact, Host: "deb.debian.org", Ecosystem: "deb", Package: "g++", Version: "14.2.0-1~deb13u1", PURL: "pkg:deb/debian/g++@14.2.0-1~deb13u1"},
		},
		{
			name:   "DebianSecurityOnMainHost",
			scheme: "http",
			host:   "deb.debian.org",
			path:   "/debian-security/dists/stable-security/InRelease",
			want:   Resource{Kind: KindMetadata, Host: "deb.debian.org", Ecosystem: "deb"},
		},
		{
			name:    "DebianHostPrefixMismatchRejected",
			scheme:  "http",
			host:    "deb.debian.org",
			path:    "/ubuntu/dists/noble/InRelease",
			wantErr: ErrUnclassified,
		},
		{
			name:    "UbuntuHostPrefixMismatchRejected",
			scheme:  "http",
			host:    "archive.ubuntu.com",
			path:    "/debian/dists/bookworm/InRelease",
			wantErr: ErrUnclassified,
		},
		{
			name:    "DebianMetadataOutsideDistsRejected",
			scheme:  "http",
			host:    "deb.debian.org",
			path:    "/debian/pool/main/InRelease",
			wantErr: ErrUnclassified,
		},
		{
			name:    "NPMDashPackageRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/-/ping",
			wantErr: ErrUnclassified,
		},
		{
			name:    "NPMEmptyScopeRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/@/pkg/1.0.0",
			wantErr: ErrUnclassified,
		},
		{
			name:    "NPMTarballNameMismatchRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/lodash/-/other-4.17.21.tgz",
			wantErr: ErrUnclassified,
		},
		{
			name:    "NPMScopedDashPackageRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/@scope/-/1.0.0",
			wantErr: ErrUnclassified,
		},
		{
			name:    "NPMTarballTrailingSlashRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/lodash/-/lodash-4.17.21.tgz/",
			wantErr: ErrUnclassified,
		},
		{
			name:    "NPMInvalidVersionRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/lodash/bad:ver",
			wantErr: ErrUnclassified,
		},
		{
			name:   "NPMDistTagMetadata",
			scheme: "https",
			host:   "registry.npmjs.org",
			path:   "/pnpm/latest",
			want:   Resource{Kind: KindMetadata, Host: "registry.npmjs.org", Ecosystem: "npm", Package: "pnpm", Version: "latest"},
		},
		{
			name:    "CratesUnknownSubpathRejected",
			scheme:  "https",
			host:    "crates.io",
			path:    "/api/v1/crates/rand/0.7.2/yank",
			wantErr: ErrUnclassified,
		},
		{
			name:    "MavenColonSegmentRejected",
			scheme:  "https",
			host:    "repo1.maven.org",
			path:    "/maven2/org/foo:bar/baz/1.0/baz-1.0.jar",
			wantErr: ErrUnclassified,
		},
		{
			name:    "GitHubReleaseAssetRejected",
			scheme:  "https",
			host:    "github.com",
			path:    "/owner/repo/releases/download/v1.0.0/pkg-1.0.0.whl",
			wantErr: ErrUnclassified,
		},
		{
			name:    "GitHubRawFileRejected",
			scheme:  "https",
			host:    "github.com",
			path:    "/owner/repo/raw/main/dist/index.js",
			wantErr: ErrUnclassified,
		},
		{
			name:    "GitHubReceivePackRejected",
			scheme:  "https",
			host:    "github.com",
			path:    "/owner/repo/git-receive-pack",
			wantErr: ErrUnclassified,
		},
		{
			name:    "GitHubDotGitRepoRejected",
			scheme:  "https",
			host:    "github.com",
			path:    "/owner/..git/info/refs",
			wantErr: ErrUnclassified,
		},
		{
			name:   "GitHubInfoRefs",
			scheme: "https",
			host:   "github.com",
			path:   "/owner/repo.git/info/refs",
			want:   Resource{Kind: KindMetadata, Host: "github.com", Ecosystem: "github", Repo: "owner/repo"},
		},
		{
			name:   "GitHubUploadPack",
			scheme: "https",
			host:   "github.com",
			path:   "/owner/repo.git/git-upload-pack",
			want:   Resource{Kind: KindGit, Host: "github.com", Ecosystem: "github", Repo: "owner/repo", PURL: "pkg:github/owner/repo"},
		},
		{
			name:    "OCIUploadsRejected",
			scheme:  "https",
			host:    "registry-1.docker.io",
			path:    "/v2/library/alpine/blobs/uploads",
			wantErr: ErrUnclassified,
		},
		{
			name:   "DockerAuthToken",
			scheme: "https",
			host:   "auth.docker.io",
			path:   "/token",
			want:   Resource{Kind: KindAuth, Host: "auth.docker.io", Ecosystem: "docker"},
		},
		{
			name:   "CratesAPIMetadata",
			scheme: "https",
			host:   "crates.io",
			path:   "/api/v1/crates/serde/1.0.200/dependencies",
			want:   Resource{Kind: KindMetadata, Host: "crates.io", Ecosystem: "cargo", Package: "serde", Version: "1.0.200"},
		},
		{
			name:   "CratesAPIDownload",
			scheme: "https",
			host:   "crates.io",
			path:   "/api/v1/crates/serde/1.0.200/download",
			want:   Resource{Kind: KindArtifact, Host: "crates.io", Ecosystem: "cargo", Package: "serde", Version: "1.0.200", PURL: "pkg:cargo/serde@1.0.200"},
		},
		{
			name:   "NPMVersionMetadata",
			scheme: "https",
			host:   "registry.npmjs.org",
			path:   "/lodash/4.17.21",
			want:   Resource{Kind: KindMetadata, Host: "registry.npmjs.org", Ecosystem: "npm", Package: "lodash", Version: "4.17.21"},
		},
		{
			name:   "NPMTarball",
			scheme: "https",
			host:   "registry.npmjs.org",
			path:   "/lodash/-/lodash-4.17.21.tgz",
			want:   Resource{Kind: KindArtifact, Host: "registry.npmjs.org", Ecosystem: "npm", Package: "lodash", Version: "4.17.21", PURL: "pkg:npm/lodash@4.17.21"},
		},
		{
			name:   "MavenArtifact",
			scheme: "https",
			host:   "repo1.maven.org",
			path:   "/maven2/com/google/guava/guava/33.0.0-jre/guava-33.0.0-jre.jar",
			want:   Resource{Kind: KindArtifact, Host: "repo1.maven.org", Ecosystem: "maven", Package: "com.google.guava:guava", Version: "33.0.0-jre", PURL: "pkg:maven/com.google.guava/guava@33.0.0-jre"},
		},
		{
			name:   "GradlePluginPortalArtifact",
			scheme: "https",
			host:   "plugins.gradle.org",
			path:   "/m2/com/example/plugin/1.0.0/plugin-1.0.0.jar",
			want:   Resource{Kind: KindArtifact, Host: "plugins.gradle.org", Ecosystem: "maven", Package: "com.example:plugin", Version: "1.0.0", PURL: "pkg:maven/com.example/plugin@1.0.0"},
		},
		{
			name:   "PyPISimplePreservesPackage",
			scheme: "https",
			host:   "pypi.org",
			path:   "/simple/Requests/",
			want:   Resource{Kind: KindMetadata, Host: "pypi.org", Ecosystem: "pypi", Package: "Requests"},
		},
		{
			name:   "PyPIWheelMetadataPreservesPackage",
			scheme: "https",
			host:   "files.pythonhosted.org",
			path:   "/packages/84/c2/80633736cd183ee4a62107413def345f7e6e3c01563dbca1417363cf957e/build-1.2.2.post1-py3-none-any.whl.metadata",
			want:   Resource{Kind: KindMetadata, Host: "files.pythonhosted.org", Ecosystem: "pypi", Package: "build", Version: "1.2.2.post1"},
		},
		{
			name:    "PyPIMalformedMetadataRejected",
			scheme:  "https",
			host:    "files.pythonhosted.org",
			path:    "/packages/84/c2/80633736cd183ee4a62107413def345f7e6e3c01563dbca1417363cf957e/bad.whl.metadata",
			wantErr: ErrUnclassified,
		},
		{
			name:   "MirrorGCRManifest",
			scheme: "https",
			host:   "mirror.gcr.io",
			path:   "/v2/library/alpine/manifests/3.21",
			want:   Resource{Kind: KindArtifact, Host: "mirror.gcr.io", Ecosystem: "docker", Package: "library/alpine", Version: "3.21", PURL: "pkg:docker/library/alpine@3.21"},
		},
		{
			name:   "QuayManifest",
			scheme: "https",
			host:   "quay.io",
			path:   "/v2/pypa/manylinux_2_28_x86_64/manifests/sha256:0123456789abcdef",
			want:   Resource{Kind: KindArtifact, Host: "quay.io", Ecosystem: "docker", Package: "pypa/manylinux_2_28_x86_64", Version: "sha256:0123456789abcdef", PURL: "pkg:docker/pypa/manylinux_2_28_x86_64@sha256:0123456789abcdef"},
		},
		{
			name:   "QuayAuth",
			scheme: "https",
			host:   "quay.io",
			path:   "/v2/auth",
			want:   Resource{Kind: KindAuth, Host: "quay.io", Ecosystem: "docker"},
		},
		{
			name:   "OCIV2Probe",
			scheme: "https",
			host:   "registry-1.docker.io",
			path:   "/v2",
			want:   Resource{Kind: KindAuth, Host: "registry-1.docker.io", Ecosystem: "docker"},
		},
		{
			name:   "OCIV2ProbeTrailingSlash",
			scheme: "https",
			host:   "registry-1.docker.io",
			path:   "/v2/",
			want:   Resource{Kind: KindAuth, Host: "registry-1.docker.io", Ecosystem: "docker"},
		},
		{
			name:    "OCIV2AuthNonQuayRejected",
			scheme:  "https",
			host:    "registry-1.docker.io",
			path:    "/v2/auth",
			wantErr: ErrUnclassified,
		},
		{
			name:   "OCISingleSegmentManifest",
			scheme: "https",
			host:   "registry-1.docker.io",
			path:   "/v2/alpine/manifests/3.21",
			want:   Resource{Kind: KindArtifact, Host: "registry-1.docker.io", Ecosystem: "docker", Package: "alpine", Version: "3.21", PURL: "pkg:docker/alpine@3.21"},
		},
		{
			name:   "OCIMultiSegmentHyphenatedManifest",
			scheme: "https",
			host:   "quay.io",
			path:   "/v2/my-org/sub-team/my-app/manifests/1.0.0",
			want:   Resource{Kind: KindArtifact, Host: "quay.io", Ecosystem: "docker", Package: "my-org/sub-team/my-app", Version: "1.0.0", PURL: "pkg:docker/my-org/sub-team/my-app@1.0.0"},
		},
		{
			name:   "QuayCDNBlob",
			scheme: "https",
			host:   "cdn01.quay.io",
			path:   "/sha256/a1/a1637aae1ee9435ad8372f51bdf6f05ed49e4a3beeba0f442980a4c23a418d74",
			want:   Resource{Kind: KindArtifact, Host: "cdn01.quay.io", Ecosystem: "docker-blob", Version: "sha256:a1637aae1ee9435ad8372f51bdf6f05ed49e4a3beeba0f442980a4c23a418d74"},
		},
		{
			name:   "DockerHubCloudFrontCDNBlob",
			scheme: "https",
			host:   "production.cloudfront.docker.com",
			path:   "/registry-v2/docker/registry/v2/blobs/sha256/a1/a1637aae1ee9435ad8372f51bdf6f05ed49e4a3beeba0f442980a4c23a418d74/data",
			want:   Resource{Kind: KindArtifact, Host: "production.cloudfront.docker.com", Ecosystem: "docker-blob", Version: "sha256:a1637aae1ee9435ad8372f51bdf6f05ed49e4a3beeba0f442980a4c23a418d74"},
		},
		{
			name:   "DockerHubCloudflareCDNBlob",
			scheme: "https",
			host:   "production.cloudflare.docker.com",
			path:   "/registry-v2/docker/registry/v2/blobs/sha256/87/871d48e9bf6b789a439a4a19c1e152009924d818e60f7c51e498573223cd7cda/data",
			want:   Resource{Kind: KindArtifact, Host: "production.cloudflare.docker.com", Ecosystem: "docker-blob", Version: "sha256:871d48e9bf6b789a439a4a19c1e152009924d818e60f7c51e498573223cd7cda"},
		},
		{
			name:    "DockerHubCDNV2ProbeRejected",
			scheme:  "https",
			host:    "production.cloudfront.docker.com",
			path:    "/registry-v2/docker/registry/v2/",
			wantErr: ErrUnclassified,
		},
		{
			name:   "AlpineHyphenatedPackage",
			scheme: "https",
			host:   "dl-cdn.alpinelinux.org",
			path:   "/alpine/v3.21/main/x86_64/ncurses-terminfo-base-6.5_p20241006-r3.apk",
			want:   Resource{Kind: KindArtifact, Host: "dl-cdn.alpinelinux.org", Ecosystem: "alpine", Package: "ncurses-terminfo-base", Version: "6.5_p20241006-r3", PURL: "pkg:alpine/ncurses-terminfo-base@6.5_p20241006-r3"},
		},
		{
			name:   "AlpineIndex",
			scheme: "https",
			host:   "dl-cdn.alpinelinux.org",
			path:   "/alpine/v3.21/main/x86_64/APKINDEX.tar.gz",
			want:   Resource{Kind: KindMetadata, Host: "dl-cdn.alpinelinux.org", Ecosystem: "alpine"},
		},
		{
			name:   "UbuntuSecurityDeb",
			scheme: "http",
			host:   "security.ubuntu.com",
			path:   "/ubuntu/pool/main/o/openssl/libssl3t64_3.0.13-0ubuntu3.5_amd64.deb",
			want:   Resource{Kind: KindArtifact, Host: "security.ubuntu.com", Ecosystem: "deb", Package: "libssl3t64", Version: "3.0.13-0ubuntu3.5", PURL: "pkg:deb/ubuntu/libssl3t64@3.0.13-0ubuntu3.5"},
		},
		{
			name:   "PyPISimpleRoot",
			scheme: "https",
			host:   "pypi.org",
			path:   "/simple/",
			want:   Resource{Kind: KindMetadata, Host: "pypi.org", Ecosystem: "pypi"},
		},
		{
			name:   "PyPISimpleNoTrailingSlash",
			scheme: "https",
			host:   "pypi.org",
			path:   "/simple/requests",
			want:   Resource{Kind: KindMetadata, Host: "pypi.org", Ecosystem: "pypi", Package: "requests"},
		},
		{
			name:   "PyPIJSONPackage",
			scheme: "https",
			host:   "pypi.org",
			path:   "/pypi/requests/json",
			want:   Resource{Kind: KindMetadata, Host: "pypi.org", Ecosystem: "pypi", Package: "requests"},
		},
		{
			name:   "PyPIJSONVersion",
			scheme: "https",
			host:   "pypi.org",
			path:   "/pypi/requests/2.31.0/json",
			want:   Resource{Kind: KindMetadata, Host: "pypi.org", Ecosystem: "pypi", Package: "requests", Version: "2.31.0"},
		},
		{
			name:    "PyPIBareEndpointRejected",
			scheme:  "https",
			host:    "pypi.org",
			path:    "/pypi",
			wantErr: ErrUnclassified,
		},
		{
			name:   "NPMUnscopedPackument",
			scheme: "https",
			host:   "registry.npmjs.org",
			path:   "/lodash",
			want:   Resource{Kind: KindMetadata, Host: "registry.npmjs.org", Ecosystem: "npm", Package: "lodash"},
		},
		{
			name:   "NPMScopedEncodedPackument",
			scheme: "https",
			host:   "registry.npmjs.org",
			path:   "/@babel%2fcore",
			want:   Resource{Kind: KindMetadata, Host: "registry.npmjs.org", Ecosystem: "npm", Package: "@babel/core"},
		},
		{
			name:   "NPMScopedUpperEncodedPackument",
			scheme: "https",
			host:   "registry.npmjs.org",
			path:   "/@babel%2Fcore",
			want:   Resource{Kind: KindMetadata, Host: "registry.npmjs.org", Ecosystem: "npm", Package: "@babel/core"},
		},
		{
			name:   "NPMScopedEncodedTarball",
			scheme: "https",
			host:   "registry.yarnpkg.com",
			path:   "/@babel%2fcode-frame/-/code-frame-7.29.7.tgz",
			want:   Resource{Kind: KindArtifact, Host: "registry.yarnpkg.com", Ecosystem: "npm", Package: "@babel/code-frame", Version: "7.29.7", PURL: "pkg:npm/@babel/code-frame@7.29.7"},
		},
		{
			name:    "NPMScopedDoubleEncodedSlashRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/@babel%2fcore%2Fextra",
			wantErr: ErrUnclean,
		},
		{
			name:    "NPMScopedEncodedDotSegmentRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/@babel%2f..",
			wantErr: ErrUnclean,
		},
		{
			name:    "NPMScopedEncodedEmptyScopeRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/@%2fcore",
			wantErr: ErrUnclean,
		},
		{
			name:   "NPMAdvisoriesBulk",
			scheme: "https",
			host:   "registry.npmjs.org",
			path:   "/-/npm/v1/security/advisories/bulk",
			want:   Resource{Kind: KindMetadata, Host: "registry.npmjs.org", Ecosystem: "npm"},
		},
		{
			name:   "NPMAudits",
			scheme: "https",
			host:   "registry.npmjs.org",
			path:   "/-/npm/v1/security/audits",
			want:   Resource{Kind: KindMetadata, Host: "registry.npmjs.org", Ecosystem: "npm"},
		},
		{
			name:   "NPMAuditsQuick",
			scheme: "https",
			host:   "registry.npmjs.org",
			path:   "/-/npm/v1/security/audits/quick",
			want:   Resource{Kind: KindMetadata, Host: "registry.npmjs.org", Ecosystem: "npm"},
		},
		{
			name:   "NPMAttestationUnscoped",
			scheme: "https",
			host:   "registry.npmjs.org",
			path:   "/-/npm/v1/attestations/rollup@4.70.0",
			want:   Resource{Kind: KindMetadata, Host: "registry.npmjs.org", Ecosystem: "npm", Package: "rollup", Version: "4.70.0"},
		},
		{
			name:   "NPMAttestationScoped",
			scheme: "https",
			host:   "registry.npmjs.org",
			path:   "/-/npm/v1/attestations/@rollup/rollup-linux-x64-gnu@4.70.0",
			want:   Resource{Kind: KindMetadata, Host: "registry.npmjs.org", Ecosystem: "npm", Package: "@rollup/rollup-linux-x64-gnu", Version: "4.70.0"},
		},
		{
			name:   "NPMAttestationScopedEncoded",
			scheme: "https",
			host:   "registry.npmjs.org",
			path:   "/-/npm/v1/attestations/@rollup%2frollup-linux-x64-gnu@4.70.0",
			want:   Resource{Kind: KindMetadata, Host: "registry.npmjs.org", Ecosystem: "npm", Package: "@rollup/rollup-linux-x64-gnu", Version: "4.70.0"},
		},
		{
			name:    "NPMAttestationMissingVersionRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/-/npm/v1/attestations/@rollup/rollup-linux-x64-gnu",
			wantErr: ErrUnclassified,
		},
		{
			name:    "NPMUnknownDashEndpointRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/-/v1/search",
			wantErr: ErrUnclassified,
		},
		{
			name:    "NPMBareDashRejected",
			scheme:  "https",
			host:    "registry.npmjs.org",
			path:    "/-",
			wantErr: ErrUnclassified,
		},
		{
			name:   "StaticCratesDownload",
			scheme: "https",
			host:   "static.crates.io",
			path:   "/crates/serde/serde-1.0.217.crate",
			want:   Resource{Kind: KindArtifact, Host: "static.crates.io", Ecosystem: "cargo", Package: "serde", Version: "1.0.217", PURL: "pkg:cargo/serde@1.0.217"},
		},
		{
			name:   "StaticCratesVersionDownload",
			scheme: "https",
			host:   "static.crates.io",
			path:   "/crates/ascii/1.1.0/download",
			want:   Resource{Kind: KindArtifact, Host: "static.crates.io", Ecosystem: "cargo", Package: "ascii", Version: "1.1.0", PURL: "pkg:cargo/ascii@1.1.0"},
		},
		{
			name:    "StaticCratesUnknownSubpathRejected",
			scheme:  "https",
			host:    "static.crates.io",
			path:    "/crates/ascii/1.1.0/other",
			wantErr: ErrUnclassified,
		},
		{
			name:    "StaticCratesFilenameMismatchRejected",
			scheme:  "https",
			host:    "static.crates.io",
			path:    "/crates/foo/bar-1.0.0.crate",
			wantErr: ErrUnclassified,
		},
		{
			name:   "IndexCratesConfig",
			scheme: "https",
			host:   "index.crates.io",
			path:   "/config.json",
			want:   Resource{Kind: KindMetadata, Host: "index.crates.io", Ecosystem: "cargo"},
		},
		{
			name:   "IndexCratesOneChar",
			scheme: "https",
			host:   "index.crates.io",
			path:   "/1/a",
			want:   Resource{Kind: KindMetadata, Host: "index.crates.io", Ecosystem: "cargo", Package: "a"},
		},
		{
			name:   "IndexCratesThreeChar",
			scheme: "https",
			host:   "index.crates.io",
			path:   "/3/a/abc",
			want:   Resource{Kind: KindMetadata, Host: "index.crates.io", Ecosystem: "cargo", Package: "abc"},
		},
		{
			name:    "IndexCratesUnknownPathRejected",
			scheme:  "https",
			host:    "index.crates.io",
			path:    "/unknown",
			wantErr: ErrUnclassified,
		},
		{
			name:   "IndexCratesSparse",
			scheme: "https",
			host:   "index.crates.io",
			path:   "/se/rd/serde",
			want:   Resource{Kind: KindMetadata, Host: "index.crates.io", Ecosystem: "cargo", Package: "serde"},
		},
		{
			name:   "TimewarpRawCratesIndex",
			scheme: "https",
			host:   "raw.githubusercontent.com",
			path:   "/rust-lang/crates.io-index/b5d9a23bbcc728011b9c8ff3796252b687f8a46a/cf/g-/cfg-if",
			want:   Resource{Kind: KindMetadata, Host: "raw.githubusercontent.com", Ecosystem: "cargo", Package: "cfg-if"},
		},
		{
			name:    "RawGitHubOtherRepoRejected",
			scheme:  "https",
			host:    "raw.githubusercontent.com",
			path:    "/other/repo/b5d9a23bbcc728011b9c8ff3796252b687f8a46a/file.sh",
			wantErr: ErrUnclassified,
		},
		{
			name:   "CratesIndexCommitAPIHead",
			scheme: "https",
			host:   "api.github.com",
			path:   "/repos/rust-lang/crates.io-index/commits/HEAD",
			want:   Resource{Kind: KindMetadata, Host: "api.github.com", Ecosystem: "cargo"},
		},
		{
			name:   "CratesIndexCommitAPIMaster",
			scheme: "https",
			host:   "api.github.com",
			path:   "/repos/rust-lang/crates.io-index/commits/master",
			want:   Resource{Kind: KindMetadata, Host: "api.github.com", Ecosystem: "cargo"},
		},
		{
			name:    "CratesIndexCommitAPISHARejected",
			scheme:  "https",
			host:    "api.github.com",
			path:    "/repos/rust-lang/crates.io-index/commits/b5d9a23bbcc728011b9c8ff3796252b687f8a46a",
			wantErr: ErrUnclassified,
		},
		{
			name:    "GitHubAPIOtherRepoRejected",
			scheme:  "https",
			host:    "api.github.com",
			path:    "/repos/other/repo/commits/HEAD",
			wantErr: ErrUnclassified,
		},
		{
			name:   "MavenApacheHost",
			scheme: "https",
			host:   "repo.maven.apache.org",
			path:   "/maven2/org/apache/commons/commons-lang3/3.12.0/commons-lang3-3.12.0.jar",
			want:   Resource{Kind: KindArtifact, Host: "repo.maven.apache.org", Ecosystem: "maven", Package: "org.apache.commons:commons-lang3", Version: "3.12.0", PURL: "pkg:maven/org.apache.commons/commons-lang3@3.12.0"},
		},
		{
			name:   "MavenSingleSegmentGroupArtifact",
			scheme: "https",
			host:   "repo.maven.apache.org",
			path:   "/maven2/commons-io/commons-io/2.6/commons-io-2.6.jar",
			want:   Resource{Kind: KindArtifact, Host: "repo.maven.apache.org", Ecosystem: "maven", Package: "commons-io:commons-io", Version: "2.6", PURL: "pkg:maven/commons-io/commons-io@2.6"},
		},
		{
			name:   "MavenSingleSegmentGroupMetadata",
			scheme: "https",
			host:   "repo.maven.apache.org",
			path:   "/maven2/commons-io/commons-io/maven-metadata.xml",
			want:   Resource{Kind: KindMetadata, Host: "repo.maven.apache.org", Ecosystem: "maven", Package: "commons-io:commons-io"},
		},
		{
			name:   "MavenMetadataChecksum",
			scheme: "https",
			host:   "repo.maven.apache.org",
			path:   "/maven2/commons-io/commons-io/maven-metadata.xml.sha1",
			want:   Resource{Kind: KindMetadata, Host: "repo.maven.apache.org", Ecosystem: "maven", Package: "commons-io:commons-io"},
		},
		{
			name:   "MavenSnapshotMetadata",
			scheme: "https",
			host:   "repo.maven.apache.org",
			path:   "/maven2/org/foo/bar/1.0-SNAPSHOT/maven-metadata.xml",
			want:   Resource{Kind: KindMetadata, Host: "repo.maven.apache.org", Ecosystem: "maven", Package: "org.foo:bar", Version: "1.0-SNAPSHOT"},
		},
		{
			name:    "MavenFilenameMismatchRejected",
			scheme:  "https",
			host:    "repo.maven.apache.org",
			path:    "/maven2/org/foo/bar/1.0/other-1.0.jar",
			wantErr: ErrUnclassified,
		},
		{
			name:   "GradlePluginArtifact",
			scheme: "https",
			host:   "plugins-artifacts.gradle.org",
			path:   "/org.gradle.kotlin/gradle-kotlin-dsl-plugins/2.1.7/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef/gradle-kotlin-dsl-plugins-2.1.7.jar",
			want:   Resource{Kind: KindArtifact, Host: "plugins-artifacts.gradle.org", Ecosystem: "maven", Package: "org.gradle.kotlin:gradle-kotlin-dsl-plugins", Version: "2.1.7", PURL: "pkg:maven/org.gradle.kotlin/gradle-kotlin-dsl-plugins@2.1.7"},
		},
		{
			name:   "GradlePluginArtifactChecksum",
			scheme: "https",
			host:   "plugins-artifacts.gradle.org",
			path:   "/org.gradle.kotlin/gradle-kotlin-dsl-plugins/2.1.7/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef/gradle-kotlin-dsl-plugins-2.1.7.pom.sha1",
			want:   Resource{Kind: KindMetadata, Host: "plugins-artifacts.gradle.org", Ecosystem: "maven", Package: "org.gradle.kotlin:gradle-kotlin-dsl-plugins", Version: "2.1.7"},
		},
		{
			name:    "GradlePluginArtifactBadDigestRejected",
			scheme:  "https",
			host:    "plugins-artifacts.gradle.org",
			path:    "/org.gradle.kotlin/gradle-kotlin-dsl-plugins/2.1.7/notasha256/gradle-kotlin-dsl-plugins-2.1.7.jar",
			wantErr: ErrUnclassified,
		},
		{
			name:   "RubyGemsRootMetadata",
			scheme: "https",
			host:   "index.rubygems.org",
			path:   "/",
			want:   Resource{Kind: KindMetadata, Host: "index.rubygems.org", Ecosystem: "rubygems"},
		},
		{
			name:   "RubyGemsAPISpecs",
			scheme: "https",
			host:   "api.rubygems.org",
			path:   "/specs.4.8.gz",
			want:   Resource{Kind: KindMetadata, Host: "api.rubygems.org", Ecosystem: "rubygems"},
		},
		{
			name:   "RubyGemsInfo",
			scheme: "https",
			host:   "index.rubygems.org",
			path:   "/info/rake",
			want:   Resource{Kind: KindMetadata, Host: "index.rubygems.org", Ecosystem: "rubygems", Package: "rake"},
		},
		{
			name:   "RubyGemsAPIQuickGemspec",
			scheme: "https",
			host:   "api.rubygems.org",
			path:   "/quick/Marshal.4.8/rake-13.2.1.gemspec.rz",
			want:   Resource{Kind: KindMetadata, Host: "api.rubygems.org", Ecosystem: "rubygems", Package: "rake", Version: "13.2.1"},
		},
		{
			name:   "RubyGemsPlatformGemspecWithTrailingDigits",
			scheme: "https",
			host:   "rubygems.org",
			path:   "/quick/Marshal.4.8/nokogiri-1.6.0-x86-mswin32-60.gemspec.rz",
			want:   Resource{Kind: KindMetadata, Host: "rubygems.org", Ecosystem: "rubygems", Package: "nokogiri", Version: "1.6.0"},
		},
		{
			name:    "RubyGemsMalformedGemspecRejected",
			scheme:  "https",
			host:    "rubygems.org",
			path:    "/quick/Marshal.4.8/notaversion.gemspec.rz",
			wantErr: ErrUnclassified,
		},
		{
			name:   "RubyGemsAPIVersions",
			scheme: "https",
			host:   "rubygems.org",
			path:   "/api/v1/versions/rake.json",
			want:   Resource{Kind: KindMetadata, Host: "rubygems.org", Ecosystem: "rubygems", Package: "rake"},
		},
		{
			name:    "RubyGemsEmptyJSONNameRejected",
			scheme:  "https",
			host:    "rubygems.org",
			path:    "/api/v1/gems/.json",
			wantErr: ErrUnclassified,
		},
		{
			name:   "RubyGemsDownload",
			scheme: "https",
			host:   "rubygems.org",
			path:   "/downloads/rake-13.2.1.gem",
			want:   Resource{Kind: KindArtifact, Host: "rubygems.org", Ecosystem: "rubygems", Package: "rake", Version: "13.2.1", PURL: "pkg:gem/rake@13.2.1"},
		},
		{
			name:   "RubyGemsPlatformDownload",
			scheme: "https",
			host:   "rubygems.org",
			path:   "/gems/nokogiri-1.6.0-x86-mswin32-60.gem",
			want:   Resource{Kind: KindArtifact, Host: "rubygems.org", Ecosystem: "rubygems", Package: "nokogiri", Version: "1.6.0", PURL: "pkg:gem/nokogiri@1.6.0?platform=x86-mswin32-60"},
		},
		{
			name:   "RubyGemsDefaultPlatformDownload",
			scheme: "https",
			host:   "rubygems.org",
			path:   "/gems/rake-13.2.1-ruby.gem",
			want:   Resource{Kind: KindArtifact, Host: "rubygems.org", Ecosystem: "rubygems", Package: "rake", Version: "13.2.1", PURL: "pkg:gem/rake@13.2.1"},
		},
		{
			name:   "RubyGemsInteriorNumericSegmentName",
			scheme: "https",
			host:   "rubygems.org",
			path:   "/gems/utf-8-validator-1.0.0.gem",
			want:   Resource{Kind: KindArtifact, Host: "rubygems.org", Ecosystem: "rubygems", Package: "utf-8-validator", Version: "1.0.0", PURL: "pkg:gem/utf-8-validator@1.0.0"},
		},
		{
			name:   "RubyGemsSingleIntVersion",
			scheme: "https",
			host:   "rubygems.org",
			path:   "/gems/foo-1-x86_64-linux.gem",
			want:   Resource{Kind: KindArtifact, Host: "rubygems.org", Ecosystem: "rubygems", Package: "foo", Version: "1", PURL: "pkg:gem/foo@1?platform=x86_64-linux"},
		},
		{
			name:   "RubyGemsNumericSegmentName",
			scheme: "https",
			host:   "rubygems.org",
			path:   "/gems/iso-8601-0.1.0.gem",
			want:   Resource{Kind: KindArtifact, Host: "rubygems.org", Ecosystem: "rubygems", Package: "iso-8601", Version: "0.1.0", PURL: "pkg:gem/iso-8601@0.1.0"},
		},
		{
			name:   "ToolchainNodeMusl",
			scheme: "https",
			host:   "unofficial-builds.nodejs.org",
			path:   "/download/release/v20.11.0/node-v20.11.0-linux-x64-musl.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "unofficial-builds.nodejs.org", Ecosystem: "npm"},
		},
		{
			name:   "ToolchainNodeDist",
			scheme: "https",
			host:   "nodejs.org",
			path:   "/dist/v20.11.0/node-v20.11.0-linux-x64.tar.xz",
			want:   Resource{Kind: KindToolchain, Host: "nodejs.org", Ecosystem: "npm"},
		},
		{
			name:   "ToolchainNodeDownload",
			scheme: "https",
			host:   "nodejs.org",
			path:   "/download/release/v20.11.0/SHASUMS256.txt",
			want:   Resource{Kind: KindToolchain, Host: "nodejs.org", Ecosystem: "npm"},
		},
		{
			name:   "ToolchainRustupInit",
			scheme: "https",
			host:   "sh.rustup.rs",
			path:   "/",
			want:   Resource{Kind: KindToolchain, Host: "sh.rustup.rs", Ecosystem: "cargo"},
		},
		{
			name:    "ToolchainRustupInitNonRootRejected",
			scheme:  "https",
			host:    "sh.rustup.rs",
			path:    "/other",
			wantErr: ErrUnclassified,
		},
		{
			name:   "ToolchainRustDist",
			scheme: "https",
			host:   "static.rust-lang.org",
			path:   "/dist/channel-rust-stable.toml",
			want:   Resource{Kind: KindToolchain, Host: "static.rust-lang.org", Ecosystem: "cargo"},
		},
		{
			name:   "ToolchainRustup",
			scheme: "https",
			host:   "static.rust-lang.org",
			path:   "/rustup/release-stable.toml",
			want:   Resource{Kind: KindToolchain, Host: "static.rust-lang.org", Ecosystem: "cargo"},
		},
		{
			name:   "ToolchainGradleDistribution",
			scheme: "https",
			host:   "services.gradle.org",
			path:   "/distributions/gradle-8.10-bin.zip",
			want:   Resource{Kind: KindToolchain, Host: "services.gradle.org", Ecosystem: "maven"},
		},
		{
			name:   "ToolchainGradleVersions",
			scheme: "https",
			host:   "services.gradle.org",
			path:   "/versions/current",
			want:   Resource{Kind: KindToolchain, Host: "services.gradle.org", Ecosystem: "maven"},
		},
		{
			name:   "ToolchainPythonOrgWWW",
			scheme: "https",
			host:   "www.python.org",
			path:   "/ftp/python/3.12.0/Python-3.12.0.tgz",
			want:   Resource{Kind: KindToolchain, Host: "www.python.org", Ecosystem: "pypi"},
		},
		{
			name:   "ToolchainPythonOrg",
			scheme: "https",
			host:   "python.org",
			path:   "/ftp/python/3.12.0/Python-3.12.0.tgz",
			want:   Resource{Kind: KindToolchain, Host: "python.org", Ecosystem: "pypi"},
		},
		{
			name:   "YarnBerryCLI",
			scheme: "https",
			host:   "repo.yarnpkg.com",
			path:   "/4.17.0/packages/yarnpkg-cli/bin/yarn.js",
			want:   Resource{Kind: KindToolchain, Host: "repo.yarnpkg.com", Ecosystem: "npm"},
		},
		{
			name:    "YarnBerryOtherPathRejected",
			scheme:  "https",
			host:    "repo.yarnpkg.com",
			path:    "/4.17.0/packages/yarnpkg-cli/bin/other.js",
			wantErr: ErrUnclassified,
		},
		{
			name:   "CargoDistToolchain",
			scheme: "https",
			host:   "static.rust-lang.org",
			path:   "/cargo-dist/2016-03-01/cargo-nightly-x86_64-unknown-linux-gnu.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "static.rust-lang.org", Ecosystem: "cargo"},
		},
		{
			name:   "AstralPythonRelease",
			scheme: "https",
			host:   "releases.astral.sh",
			path:   "/github/python-build-standalone/releases/download/20261201/cpython-3.11.18+20261201-x86_64-unknown-linux-musl-install_only_stripped.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "releases.astral.sh", Ecosystem: "pypi"},
		},
		{
			name:   "AstralPythonReleaseEncodedPlus",
			scheme: "https",
			host:   "releases.astral.sh",
			path:   "/github/python-build-standalone/releases/download/20261201/cpython-3.11.18%2B20261201-x86_64-unknown-linux-musl-install_only_stripped.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "releases.astral.sh", Ecosystem: "pypi"},
		},
		{
			name:    "AstralOtherRepoRejected",
			scheme:  "https",
			host:    "releases.astral.sh",
			path:    "/github/uv/releases/download/0.5.0/uv.tar.gz",
			wantErr: ErrUnclassified,
		},
		{
			name:   "RubyGemsCLITarball",
			scheme: "https",
			host:   "rubygems.org",
			path:   "/rubygems/rubygems-1.3.7.tgz",
			want:   Resource{Kind: KindToolchain, Host: "rubygems.org", Ecosystem: "rubygems"},
		},
		{
			name:    "RubyGemsAPICLITarballRejected",
			scheme:  "https",
			host:    "api.rubygems.org",
			path:    "/rubygems/rubygems-1.3.7.tgz",
			wantErr: ErrUnclassified,
		},
		{
			name:   "RubyBuilderRelease",
			scheme: "https",
			host:   "github.com",
			path:   "/ruby/ruby-builder/releases/download/ruby-3.3.11/ruby-3.3.11-ubuntu-24.04-x64.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "github.com", Ecosystem: "rubygems"},
		},
		{
			name:   "RubyBuilderPatchLevelRelease",
			scheme: "https",
			host:   "github.com",
			path:   "/ruby/ruby-builder/releases/download/ruby-2.0.0-p648/ruby-2.0.0-p648-ubuntu-24.04-x64.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "github.com", Ecosystem: "rubygems"},
		},
		{
			name:   "RubyBuilderJRubyRelease",
			scheme: "https",
			host:   "github.com",
			path:   "/ruby/ruby-builder/releases/download/jruby-9.4.12.0/jruby-9.4.12.0-ubuntu-24.04-x64.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "github.com", Ecosystem: "rubygems"},
		},
		{
			name:   "RubyBuilderToolcacheRelease",
			scheme: "https",
			host:   "github.com",
			path:   "/ruby/ruby-builder/releases/download/toolcache/ruby-1.9.3-p551-ubuntu-22.04.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "github.com", Ecosystem: "rubygems"},
		},
		{
			name:   "RubyBuilderReleaseAsset",
			scheme: "https",
			host:   "release-assets.githubusercontent.com",
			path:   "/github-production-release-asset/231106057/61874e8b-b39f-4189-a883-0c2e30d24315",
			want:   Resource{Kind: KindToolchain, Host: "release-assets.githubusercontent.com", Ecosystem: "rubygems"},
		},
		{
			name:   "PythonBuildStandaloneGitHubRelease",
			scheme: "https",
			host:   "github.com",
			path:   "/astral-sh/python-build-standalone/releases/download/20261201/cpython-3.11.18+20261201-x86_64-unknown-linux-musl-install_only_stripped.tar.zst",
			want:   Resource{Kind: KindToolchain, Host: "github.com", Ecosystem: "pypi"},
		},
		{
			name:   "PythonBuildStandaloneReleaseAsset",
			scheme: "https",
			host:   "release-assets.githubusercontent.com",
			path:   "/github-production-release-asset/162334160/abc123",
			want:   Resource{Kind: KindToolchain, Host: "release-assets.githubusercontent.com", Ecosystem: "pypi"},
		},
		{
			name:   "Temurin17Release",
			scheme: "https",
			host:   "github.com",
			path:   "/adoptium/temurin17-binaries/releases/download/jdk-17.0.14+7/OpenJDK17U-jdk_x64_linux_hotspot_17.0.14_7.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "github.com", Ecosystem: "maven"},
		},
		{
			name:   "Temurin17ReleaseEncodedPlus",
			scheme: "https",
			host:   "github.com",
			path:   "/adoptium/temurin17-binaries/releases/download/jdk-17.0.14%2B7/OpenJDK17U-jdk_x64_linux_hotspot_17.0.14_7.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "github.com", Ecosystem: "maven"},
		},
		{
			name:   "Temurin17ReleaseAsset",
			scheme: "https",
			host:   "release-assets.githubusercontent.com",
			path:   "/github-production-release-asset/372925194/def456",
			want:   Resource{Kind: KindToolchain, Host: "release-assets.githubusercontent.com", Ecosystem: "maven"},
		},
		{
			name:   "Temurin17GARelease",
			scheme: "https",
			host:   "github.com",
			path:   "/adoptium/temurin17-binaries/releases/download/jdk-17%2B35/OpenJDK17-jdk_x64_linux_hotspot_17_35.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "github.com", Ecosystem: "maven"},
		},
		{
			name:   "Temurin26Release",
			scheme: "https",
			host:   "github.com",
			path:   "/adoptium/temurin26-binaries/releases/download/jdk-26.0.2%2B10/OpenJDK26U-jdk_x64_linux_hotspot_26.0.2_10.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "github.com", Ecosystem: "maven"},
		},
		{
			name:   "Temurin27Release",
			scheme: "https",
			host:   "github.com",
			path:   "/adoptium/temurin27-binaries/releases/download/jdk-27%2B35/OpenJDK27U-jdk_x64_linux_hotspot_27_35.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "github.com", Ecosystem: "maven"},
		},
		{
			name:   "AdoptOpenJDK11Release",
			scheme: "https",
			host:   "github.com",
			path:   "/AdoptOpenJDK/openjdk11-binaries/releases/download/jdk-11.0.11%2B9/OpenJDK11U-jdk_x64_linux_hotspot_11.0.11_9.tar.gz",
			want:   Resource{Kind: KindToolchain, Host: "github.com", Ecosystem: "maven"},
		},
		{
			name:   "AdoptOpenJDK11ReleaseAsset",
			scheme: "https",
			host:   "release-assets.githubusercontent.com",
			path:   "/github-production-release-asset/140419044/jkl012",
			want:   Resource{Kind: KindToolchain, Host: "release-assets.githubusercontent.com", Ecosystem: "maven"},
		},
		{
			name:   "GradleDistributionsRelease",
			scheme: "https",
			host:   "github.com",
			path:   "/gradle/gradle-distributions/releases/download/v8.12.0/gradle-8.12-bin.zip",
			want:   Resource{Kind: KindToolchain, Host: "github.com", Ecosystem: "maven"},
		},
		{
			name:   "GradleDistributionsReleaseAsset",
			scheme: "https",
			host:   "release-assets.githubusercontent.com",
			path:   "/github-production-release-asset/696192900/ghi789",
			want:   Resource{Kind: KindToolchain, Host: "release-assets.githubusercontent.com", Ecosystem: "maven"},
		},
		{
			name:    "OtherGitHubReleaseRejected",
			scheme:  "https",
			host:    "github.com",
			path:    "/other/repo/releases/download/v1.0.0/tool.tar.gz",
			wantErr: ErrUnclassified,
		},
		{
			name:    "TemurinNonArchiveAssetRejected",
			scheme:  "https",
			host:    "github.com",
			path:    "/adoptium/temurin17-binaries/releases/download/jdk-17.0.14%2B7/OpenJDK17U-jdk_x64_linux_hotspot_17.0.14_7.tar.gz.sha256.txt",
			wantErr: ErrUnclassified,
		},
		{
			name:    "OtherReleaseAssetRejected",
			scheme:  "https",
			host:    "release-assets.githubusercontent.com",
			path:    "/github-production-release-asset/999999/61874e8b-b39f-4189-a883-0c2e30d24315",
			wantErr: ErrUnclassified,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ClassifyRequest(tc.scheme, tc.host, tc.path)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("ClassifyRequest(%q, %q, %q) err = %v, want %v", tc.scheme, tc.host, tc.path, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ClassifyRequest(%q, %q, %q) unexpected err: %v", tc.scheme, tc.host, tc.path, err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("ClassifyRequest(%q, %q, %q) mismatch (-want +got):\n%s", tc.scheme, tc.host, tc.path, diff)
			}
		})
	}
}

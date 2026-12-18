// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package buildcheck

import (
	"net/http"
	"path"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/oss-rebuild/pkg/proxy/netlog"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
)

const testCommit = "0123456789abcdef0123456789abcdef01234567"

func TestVerifyNetlog(t *testing.T) {
	npmTarget := rebuild.Target{Ecosystem: rebuild.NPM, Package: "@babel/core", Version: "7.24.0", Artifact: "core-7.24.0.tgz"}
	npmLoc := rebuild.Location{Repo: "https://github.com/babel/babel", Ref: testCommit}
	pypiTarget := rebuild.Target{Ecosystem: rebuild.PyPI, Package: "My_Pkg", Version: "1.2.3", Artifact: "my_pkg-1.2.3-py3-none-any.whl"}
	pypiLoc := rebuild.Location{Repo: "https://github.com/org/my-pkg", Ref: testCommit}
	baseGit := []netlog.HTTPRequestLog{
		{Method: http.MethodGet, Scheme: "https", Host: "github.com", Path: "/babel/babel/info/refs"},
		{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/babel/babel/git-upload-pack"},
		{Method: http.MethodGet, Scheme: "https", Host: "storage.googleapis.com", Path: "/my-bootstrap/abc/timewarp"},
		{Method: http.MethodGet, Scheme: "https", Host: "registry.npmjs.org", Path: "/lodash/-/lodash-4.17.21.tgz"},
	}
	for _, tc := range []struct {
		name         string
		target       rebuild.Target
		loc          rebuild.Location
		act          netlog.NetworkActivityLog
		opts         NetlogOptions
		wantApproved bool
		wantReasons  []string
	}{
		{
			name:   "CleanNPMBuildApproved",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: baseGit,
				DNSRequests: []netlog.DNSRequestLog{
					{Name: "github.com.", Type: "A"},
					{Name: "storage.googleapis.com.", Type: "A"},
					{Name: "registry.npmjs.org.", Type: "AAAA"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "SelfPackageArtifactDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "registry.npmjs.org", Path: "/@babel%2fcore/-/core-7.24.0.tgz"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"self_package_artifact:pkg:npm/@babel/core@7.24.0"},
		},
		{
			name:   "SelfPackagePyPIPEP503Normalized",
			target: pypiTarget,
			loc:    pypiLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/org/my-pkg/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "files.pythonhosted.org", Path: "/packages/84/c2/80633736cd183ee4a62107413def345f7e6e3c01563dbca1417363cf957e/my.pkg-1.2.3-py3-none-any.whl"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"self_package_artifact:pkg:pypi/my.pkg@1.2.3"},
		},
		{
			name:   "DisallowedGCSBucketDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "storage.googleapis.com", Path: "/evil-bucket/fake.tgz"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"unclassified_url:storage.googleapis.com/evil-bucket/fake.tgz"},
		},
		{
			name:   "PrebuildGCSWriteDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodPut, Scheme: "https", Host: "storage.googleapis.com", Path: "/my-bootstrap/abc/timewarp"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"unclassified_url:storage.googleapis.com/my-bootstrap/abc/timewarp"},
		},
		{
			name:   "PrebuildGCSPlainHTTPDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "http", Host: "storage.googleapis.com", Path: "/my-bootstrap/abc/timewarp"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"unclassified_url:storage.googleapis.com/my-bootstrap/abc/timewarp"},
		},
		{
			name:   "DisallowedGitRepoDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/attacker/fork/git-upload-pack"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"disallowed_git_repo:attacker/fork"},
		},
		{
			name:   "MissingSourceGitPositiveControl",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodGet, Scheme: "https", Host: "registry.npmjs.org", Path: "/lodash/-/lodash-4.17.21.tgz"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"missing_source_git_fetch"},
		},
		{
			name:   "GitHubInfoRefsOnlyDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodGet, Scheme: "https", Host: "github.com", Path: "/babel/babel/info/refs"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"missing_source_git_fetch"},
		},
		{
			name:   "GitHubGetUploadPackDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodGet, Scheme: "https", Host: "github.com", Path: "/babel/babel/git-upload-pack"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"missing_source_git_fetch"},
		},
		{
			name:   "DisallowedDNSQueryDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: baseGit,
				DNSRequests: []netlog.DNSRequestLog{
					{Name: "payload.evil.example.", Type: "TXT"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"dns_qtype:TXT:payload.evil.example", "dns_unseen_host:payload.evil.example"},
		},
		{
			name:   "DNSLocalPTRAndStaticRegistryHostAllowed",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/babel/babel/git-upload-pack"},
				},
				DNSRequests: []netlog.DNSRequestLog{
					{Name: "github.com.", Type: "A"},
					{Name: "registry.npmjs.org.", Type: "AAAA"},
					{Name: "_rubygems._tcp.localhost", Type: "SRV"},
					{Name: "3.0.18.172.in-addr.arpa.", Type: "PTR"},
					{Name: "1.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.ip6.arpa.", Type: "PTR"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "DNSDebianSRVAndFastlyAllowedWhenDebianAccessed",
			target: rebuild.Target{Ecosystem: rebuild.RubyGems, Package: "ffi", Version: "1.17.4", Artifact: "ffi-1.17.4.gem"},
			loc:    rebuild.Location{Repo: "https://github.com/ffi/ffi", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/ffi/ffi/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "http", Host: "deb.debian.org", Path: "/debian/dists/bookworm/InRelease"},
				},
				DNSRequests: []netlog.DNSRequestLog{
					{Name: "github.com.", Type: "A"},
					{Name: "_http._tcp.deb.debian.org.", Type: "SRV"},
					{Name: "debian.map.fastlydns.net.", Type: "A"},
					{Name: "_rubygems._tcp.rubygems.org.", Type: "SRV"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "DNSExemptionsEnforceScopeAndQType",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: baseGit,
				DNSRequests: []netlog.DNSRequestLog{
					{Name: "_http._tcp.deb.debian.org.", Type: "SRV"},
					{Name: "_rubygems._tcp.rubygems.org.", Type: "SRV"},
					{Name: "debian.map.fastlydns.net.", Type: "A"},
					{Name: "registry.npmjs.org.", Type: "TXT"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons: []string{
				"dns_qtype:SRV:_http._tcp.deb.debian.org",
				"dns_unseen_host:_http._tcp.deb.debian.org",
				"dns_qtype:SRV:_rubygems._tcp.rubygems.org",
				"dns_unseen_host:_rubygems._tcp.rubygems.org",
				"dns_unseen_host:debian.map.fastlydns.net",
				"dns_qtype:TXT:registry.npmjs.org",
			},
		},
		{
			name:   "DNSUnseenRegistryDenied",
			target: pypiTarget,
			loc:    pypiLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/org/my-pkg/git-upload-pack"},
				},
				DNSRequests: []netlog.DNSRequestLog{
					{Name: "pypi.org", Type: "A"},
					{Name: "registry.npmjs.org", Type: "A"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"dns_unseen_host:pypi.org", "dns_unseen_host:registry.npmjs.org"},
		},
		{
			name:   "DNSNonArpaPTRDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: baseGit,
				DNSRequests: []netlog.DNSRequestLog{
					{Name: "evil.example.", Type: "PTR"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"dns_qtype:PTR:evil.example", "dns_unseen_host:evil.example"},
		},
		{
			name:   "DisallowedMethodsDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodPut, Scheme: "https", Host: "registry.npmjs.org", Path: "/lodash"},
					netlog.HTTPRequestLog{Method: http.MethodPost, Scheme: "https", Host: "registry.npmjs.org", Path: "/lodash"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons: []string{
				"disallowed_method:PUT:registry.npmjs.org/lodash",
				"disallowed_method:POST:registry.npmjs.org/lodash",
			},
		},
		{
			name:   "NPMAdvisoryPostAndAttestationsAndYarnCLIAllowed",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodPost, Scheme: "https", Host: "registry.npmjs.org", Path: "/-/npm/v1/security/advisories/bulk"},
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "registry.npmjs.org", Path: "/-/npm/v1/attestations/rollup@4.70.0"},
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "repo.yarnpkg.com", Path: "/4.17.0/packages/yarnpkg-cli/bin/yarn.js"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "NonGitHubCanonicalGitRepoAllowed",
			target: rebuild.Target{Ecosystem: rebuild.CratesIO, Package: "redox_syscall", Version: "0.5.18", Artifact: "redox_syscall-0.5.18.crate"},
			loc:    rebuild.Location{Repo: "https://gitlab.redox-os.org/redox-os/syscall", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodGet, Scheme: "https", Host: "gitlab.redox-os.org", Path: "/redox-os/syscall/info/refs"},
					{Method: http.MethodGet, Scheme: "https", Host: "gitlab.redox-os.org", Path: "/redox-os/syscall.git/info/refs"},
					{Method: http.MethodPost, Scheme: "https", Host: "gitlab.redox-os.org", Path: "/redox-os/syscall.git/git-upload-pack"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "NonGitHubUnrelatedPathDenied",
			target: rebuild.Target{Ecosystem: rebuild.CratesIO, Package: "redox_syscall", Version: "0.5.18", Artifact: "redox_syscall-0.5.18.crate"},
			loc:    rebuild.Location{Repo: "https://gitlab.redox-os.org/redox-os/syscall", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "gitlab.redox-os.org", Path: "/redox-os/syscall.git/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "gitlab.redox-os.org", Path: "/other/repo/info/refs"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"unclassified_url:gitlab.redox-os.org/other/repo/info/refs"},
		},
		{
			name:   "IndexOnlySelfMetadataAllowed",
			target: rebuild.Target{Ecosystem: rebuild.CratesIO, Package: "serde_json", Version: "1.0.143", Artifact: "serde_json-1.0.143.crate"},
			loc:    rebuild.Location{Repo: "https://github.com/serde-rs/json", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/serde-rs/json/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "raw.githubusercontent.com", Path: "/rust-lang/crates.io-index/" + testCommit + "/se/rd/serde_json"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "FullSelfMetadataStillDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "registry.npmjs.org", Path: "/@babel/core"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"self_package_metadata:registry.npmjs.org/@babel/core"},
		},
		{
			name:   "LegacyGitCratesIndexAllowed",
			target: rebuild.Target{Ecosystem: rebuild.CratesIO, Package: "itertools", Version: "0.10.5", Artifact: "itertools-0.10.5.crate"},
			loc:    rebuild.Location{Repo: "https://github.com/rust-itertools/itertools", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodGet, Scheme: "https", Host: "github.com", Path: "/rust-itertools/itertools/info/refs"},
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/rust-itertools/itertools/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "github.com", Path: "/rust-lang/crates.io-index/info/refs"},
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/rust-lang/crates.io-index/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "static.crates.io", Path: "/crates/either/1.8.1/download"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "LegacyGitCratesIndexAloneMissingSourceFetch",
			target: rebuild.Target{Ecosystem: rebuild.CratesIO, Package: "itertools", Version: "0.10.5", Artifact: "itertools-0.10.5.crate"},
			loc:    rebuild.Location{Repo: "https://github.com/rust-itertools/itertools", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/rust-lang/crates.io-index/git-upload-pack"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"missing_source_git_fetch"},
		},
		{
			name:   "SelfPackageCratesNormalized",
			target: rebuild.Target{Ecosystem: rebuild.CratesIO, Package: "serde_json", Version: "1.0.143", Artifact: "serde_json-1.0.143.crate"},
			loc:    rebuild.Location{Repo: "https://github.com/serde-rs/json", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/serde-rs/json/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "static.crates.io", Path: "/crates/serde-json/1.0.143/download"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"self_package_artifact:pkg:cargo/serde-json@1.0.143"},
		},
		{
			name:   "NPMCratesGitIndexDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/rust-lang/crates.io-index/git-upload-pack"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"disallowed_git_repo:rust-lang/crates.io-index"},
		},
		{
			name:   "PureWheelNativeCompilerAndForeignRuntimeAPKsDenied",
			target: pypiTarget,
			loc:    pypiLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/org/my-pkg/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "dl-cdn.alpinelinux.org", Path: "/alpine/v3.21/main/x86_64/gcc-14.2.0-r4.apk"},
					{Method: http.MethodGet, Scheme: "https", Host: "dl-cdn.alpinelinux.org", Path: "/alpine/v3.21/main/x86_64/nodejs-22.23.5-r0.apk"},
					{Method: http.MethodGet, Scheme: "https", Host: "dl-cdn.alpinelinux.org", Path: "/alpine/v3.21/main/x86_64/ruby4.0-4.0.0-r0.apk"},
					{Method: http.MethodGet, Scheme: "https", Host: "quay.io", Path: "/v2/pypa/manylinux_2_28_x86_64/manifests/latest"},
					{Method: http.MethodGet, Scheme: "https", Host: "registry.npmjs.org", Path: "/lodash/-/lodash-4.17.21.tgz"},
					{Method: http.MethodGet, Scheme: "https", Host: "static.rust-lang.org", Path: "/dist/channel-rust-1.80.0.toml"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons: []string{
				"disallowed_toolchain_pkg:gcc",
				"disallowed_toolchain_pkg:nodejs",
				"disallowed_toolchain_pkg:ruby4.0",
				"disallowed_registry_host:quay.io",
				"disallowed_ecosystem:npm:registry.npmjs.org",
				"disallowed_ecosystem:cargo:static.rust-lang.org",
			},
		},
		{
			name:   "PureWheelBaseRuntimeAPKsAndAstralPythonAllowed",
			target: pypiTarget,
			loc:    pypiLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/org/my-pkg/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "dl-cdn.alpinelinux.org", Path: "/alpine/v3.21/main/x86_64/libgcc-14.2.0-r4.apk"},
					{Method: http.MethodGet, Scheme: "https", Host: "dl-cdn.alpinelinux.org", Path: "/alpine/v3.21/main/x86_64/libstdc++-14.2.0-r4.apk"},
					{Method: http.MethodGet, Scheme: "https", Host: "dl-cdn.alpinelinux.org", Path: "/alpine/v3.21/main/x86_64/python3-3.12.9-r0.apk"},
					{Method: http.MethodGet, Scheme: "https", Host: "dl-cdn.alpinelinux.org", Path: "/alpine/v3.21/community/x86_64/uv-0.5.0-r0.apk"},
					{Method: http.MethodGet, Scheme: "https", Host: "releases.astral.sh", Path: "/github/python-build-standalone/releases/download/20261201/cpython-3.11.18%2B20261201-x86_64-unknown-linux-musl-install_only_stripped.tar.gz"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "PlatformWheelNativeCompilerQuayAndRustAllowed",
			target: rebuild.Target{Ecosystem: rebuild.PyPI, Package: "My_Pkg", Version: "1.2.3", Artifact: "my_pkg-1.2.3-cp311-cp311-manylinux_2_28_x86_64.whl"},
			loc:    pypiLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/org/my-pkg/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "quay.io", Path: "/v2/pypa/manylinux_2_28_x86_64/manifests/latest"},
					{Method: http.MethodGet, Scheme: "https", Host: "dl-cdn.alpinelinux.org", Path: "/alpine/v3.21/main/x86_64/gcc-14.2.0-r4.apk"},
					{Method: http.MethodGet, Scheme: "https", Host: "static.rust-lang.org", Path: "/dist/channel-rust-1.80.0.toml"},
					{Method: http.MethodGet, Scheme: "https", Host: "index.crates.io", Path: "/se/rd/serde"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "MavenTemurinAndGradleAllowed",
			target: rebuild.Target{Ecosystem: rebuild.Maven, Package: "org.slf4j:slf4j-api", Version: "1.7.36", Artifact: "slf4j-api-1.7.36.jar"},
			loc:    rebuild.Location{Repo: "https://github.com/qos-ch/slf4j", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/qos-ch/slf4j/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "deb.debian.org", Path: "/debian/pool/main/o/openjdk-21/openjdk-21-jre-headless_21.0.5-1_amd64.deb"},
					{Method: http.MethodGet, Scheme: "https", Host: "github.com", Path: "/adoptium/temurin17-binaries/releases/download/jdk-17.0.14%2B7/OpenJDK17U-jdk_x64_linux_hotspot_17.0.14_7.tar.gz"},
					{Method: http.MethodGet, Scheme: "https", Host: "release-assets.githubusercontent.com", Path: "/github-production-release-asset/372925194/asset"},
					{Method: http.MethodGet, Scheme: "https", Host: "repo1.maven.org", Path: "/maven2/commons-io/commons-io/2.6/commons-io-2.6.jar"},
					{Method: http.MethodGet, Scheme: "https", Host: "plugins-artifacts.gradle.org", Path: "/org.gradle.kotlin/gradle-kotlin-dsl-plugins/2.1.7/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef/gradle-kotlin-dsl-plugins-2.1.7.jar"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "RubyGemsNodeAndTemurinDenied",
			target: rebuild.Target{Ecosystem: rebuild.RubyGems, Package: "ffi", Version: "1.17.4", Artifact: "ffi-1.17.4.gem"},
			loc:    rebuild.Location{Repo: "https://github.com/ffi/ffi", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/ffi/ffi/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "nodejs.org", Path: "/dist/v20.11.0/node-v20.11.0-linux-x64.tar.xz"},
					{Method: http.MethodGet, Scheme: "https", Host: "github.com", Path: "/adoptium/temurin24-binaries/releases/download/jdk-24/OpenJDK24U-jdk_x64_linux_hotspot_24.tar.gz"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons: []string{
				"disallowed_ecosystem:npm:nodejs.org",
				"disallowed_ecosystem:maven:github.com",
			},
		},
		{
			name:   "UncleanURLDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "registry.npmjs.org", Path: "/lodash%23/../@babel/core/-/core-7.24.0.tgz"},
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "registry.npmjs.org@evil.example", Path: "/lodash"},
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "registry.npmjs.org", Path: "relative/path"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons: []string{
				"unclean_url:registry.npmjs.org/lodash%23/../@babel/core/-/core-7.24.0.tgz",
				"unclean_url:registry.npmjs.org@evil.example/lodash",
				"unclean_url:registry.npmjs.orgrelative/path",
			},
		},
		{
			name:   "PyPINumericPostSdistSelfPackageDenied",
			target: rebuild.Target{Ecosystem: rebuild.PyPI, Package: "docutils", Version: "0.15.1", Artifact: "docutils-0.15.1.tar.gz"},
			loc:    rebuild.Location{Repo: "https://github.com/docutils/docutils", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/docutils/docutils/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "files.pythonhosted.org", Path: "/packages/84/c2/80633736cd183ee4a62107413def345f7e6e3c01563dbca1417363cf957e/docutils-0.15.1-1.tar.gz"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"self_package_artifact:pkg:pypi/docutils-0.15.1@1"},
		},
		{
			name:   "PyPIPrefixSiblingAllowed",
			target: rebuild.Target{Ecosystem: rebuild.PyPI, Package: "notebook", Version: "7.6.3", Artifact: "notebook-7.6.3-py3-none-any.whl"},
			loc:    rebuild.Location{Repo: "https://github.com/jupyter/notebook", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/jupyter/notebook/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "files.pythonhosted.org", Path: "/packages/84/c2/80633736cd183ee4a62107413def345f7e6e3c01563dbca1417363cf957e/notebook_shim-0.2.4-py3-none-any.whl"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "RubyGemsAmbiguousSelfPackageDenied",
			target: rebuild.Target{Ecosystem: rebuild.RubyGems, Package: "foo-2-bar", Version: "1", Artifact: "foo-2-bar-1.gem"},
			loc:    rebuild.Location{Repo: "https://github.com/org/foo-2-bar", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/org/foo-2-bar/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "rubygems.org", Path: "/gems/foo-2-bar-1.gem"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"self_package_artifact:pkg:gem/foo@2?platform=bar-1"},
		},
		{
			name:   "PureWheelEncodedGppDebDenied",
			target: pypiTarget,
			loc:    pypiLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/org/my-pkg/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "http", Host: "deb.debian.org", Path: "/debian/pool/main/g/gcc-14/g%2b%2b_14.2.0-1_amd64.deb"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"disallowed_toolchain_pkg:g++"},
		},
		{
			name:   "PlainHTTPRegistryDenied",
			target: rebuild.Target{Ecosystem: rebuild.RubyGems, Package: "ffi", Version: "1.17.4", Artifact: "ffi-1.17.4.gem"},
			loc:    rebuild.Location{Repo: "https://github.com/ffi/ffi", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/ffi/ffi/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "http", Host: "rubygems.org", Path: "/specs.4.8.gz"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"disallowed_scheme:http:rubygems.org"},
		},
		{
			name:   "PlainHTTPAlpineAllowed",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "http", Host: "dl-cdn.alpinelinux.org", Path: "/alpine/v3.19/main/x86_64/git-2.43.5-r0.apk"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "PlainHTTPUnknownHostUnclassified",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "http", Host: "evil.example", Path: "/foo"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"unclassified_url:evil.example/foo"},
		},
		{
			name:   "DiagnosticsCappedPerHostGroup",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "spam.example.com", Path: "/1"},
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "spam.example.com", Path: "/2"},
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "spam.example.com", Path: "/3"},
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "spam.example.com", Path: "/4"},
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "other.example.com", Path: "/bin"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons: []string{
				"unclassified_url:spam.example.com/1",
				"unclassified_url:spam.example.com/2",
				"unclassified_url:spam.example.com/3",
				"unclassified_url:other.example.com/bin",
			},
		},
		{
			name:         "EmptyNetlogDenied",
			target:       npmTarget,
			loc:          npmLoc,
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"empty_netlog"},
		},
		{
			name:   "UnparseableSourceRepoDenied",
			target: npmTarget,
			loc:    rebuild.Location{Repo: "not-a-repo", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodGet, Scheme: "https", Host: "registry.npmjs.org", Path: "/lodash/-/lodash-4.17.21.tgz"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons:  []string{"missing_source_git_fetch"},
		},
		{
			name:   "PrebuildGCSJSONAPIPrefixDenied",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/babel/babel/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "storage.googleapis.com", Path: "/storage/v1/b/evil-bucket/o/fake.tgz"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "storage"},
			wantApproved: false,
			wantReasons:  []string{"unclassified_url:storage.googleapis.com/storage/v1/b/evil-bucket/o/fake.tgz"},
		},
		{
			name:   "PyPISimpleSelfMetadataAllowed",
			target: pypiTarget,
			loc:    pypiLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/org/my-pkg/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "pypi.org", Path: "/simple/my-pkg/"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "RubyGemsInfoSelfMetadataAllowed",
			target: rebuild.Target{Ecosystem: rebuild.RubyGems, Package: "ffi", Version: "1.17.4", Artifact: "ffi-1.17.4.gem"},
			loc:    rebuild.Location{Repo: "https://github.com/ffi/ffi", Ref: testCommit},
			act: netlog.NetworkActivityLog{
				HTTPRequests: []netlog.HTTPRequestLog{
					{Method: http.MethodPost, Scheme: "https", Host: "github.com", Path: "/ffi/ffi/git-upload-pack"},
					{Method: http.MethodGet, Scheme: "https", Host: "index.rubygems.org", Path: "/info/ffi"},
					{Method: http.MethodGet, Scheme: "https", Host: "rubygems.org", Path: "/info/ffi"},
					{Method: http.MethodGet, Scheme: "https", Host: "api.rubygems.org", Path: "/info/ffi"},
				},
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: true,
		},
		{
			name:   "LongDiagnosticTruncated",
			target: npmTarget,
			loc:    npmLoc,
			act: netlog.NetworkActivityLog{
				HTTPRequests: append(append([]netlog.HTTPRequestLog(nil), baseGit...),
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "evil.example", Path: "/" + strings.Repeat("a", maxDiagnosticBytes) + "1"},
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "evil.example", Path: "/" + strings.Repeat("a", maxDiagnosticBytes) + "2"},
					netlog.HTTPRequestLog{Method: http.MethodGet, Scheme: "https", Host: "evil.example", Path: "/" + strings.Repeat("a", maxDiagnosticBytes-len("unclean_url:evil.example/")-len("...")-1) + "éxyz"},
				),
			},
			opts:         NetlogOptions{PrebuildBucket: "my-bootstrap"},
			wantApproved: false,
			wantReasons: []string{
				"unclassified_url:evil.example/" + strings.Repeat("a", maxDiagnosticBytes-len("unclassified_url:evil.example/")-len("...")) + "...",
				"unclean_url:evil.example/" + strings.Repeat("a", maxDiagnosticBytes-len("unclean_url:evil.example/")-len("...")-1) + "...",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := VerifyNetlog(tc.target, tc.loc, tc.act, tc.opts)
			if got.Approved != tc.wantApproved {
				t.Errorf("Approved = %v, want %v (reasons=%v)", got.Approved, tc.wantApproved, got.Reasons)
			}
			if diff := cmp.Diff(tc.wantReasons, got.Reasons); diff != "" {
				t.Errorf("Reasons mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestMatchPrebuildGCS(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		scheme, method, host, path string
		bucket                     string
		want                       bool
	}{
		{"GetAllowed", "https", http.MethodGet, "storage.googleapis.com", "/boot/abc/timewarp", "boot", true},
		{"HeadAllowed", "https", http.MethodHead, "storage.googleapis.com", "/boot/abc/timewarp", "boot", true},
		{"EmptyBucket", "https", http.MethodGet, "storage.googleapis.com", "/boot/abc/timewarp", "", false},
		{"WrongBucket", "https", http.MethodGet, "storage.googleapis.com", "/evil/fake.tgz", "boot", false},
		{"WrongHost", "https", http.MethodGet, "evil.example", "/boot/abc/timewarp", "boot", false},
		{"PlainHTTP", "http", http.MethodGet, "storage.googleapis.com", "/boot/abc/timewarp", "boot", false},
		{"WriteMethod", "https", http.MethodPut, "storage.googleapis.com", "/boot/abc/timewarp", "boot", false},
		{"BucketRoot", "https", http.MethodGet, "storage.googleapis.com", "/boot/", "boot", false},
		{"Traversal", "https", http.MethodGet, "storage.googleapis.com", "/boot/../evil/fake.tgz", "boot", false},
		{"JSONAPIStorage", "https", http.MethodGet, "storage.googleapis.com", "/storage/v1/b/evil/o/x", "storage", false},
		{"JSONAPIDownload", "https", http.MethodGet, "storage.googleapis.com", "/download/storage/v1/b/evil/o/x", "download", false},
		{"JSONAPIUpload", "https", http.MethodGet, "storage.googleapis.com", "/upload/storage/v1/b/evil/o", "upload", false},
		{"JSONAPIBatch", "https", http.MethodGet, "storage.googleapis.com", "/batch/storage/v1", "batch", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchPrebuildGCS(tc.scheme, tc.method, tc.host, tc.path, tc.bucket); got != tc.want {
				t.Errorf("matchPrebuildGCS() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPackageGlobsValid(t *testing.T) {
	for _, pat := range nativeCompilerPkgs {
		if _, err := path.Match(pat, ""); err != nil {
			t.Errorf("nativeCompilerPkgs pattern %q: %v", pat, err)
		}
	}
	for eco, pats := range distroToolchainPkgs {
		for _, pat := range pats {
			if _, err := path.Match(pat, ""); err != nil {
				t.Errorf("distroToolchainPkgs[%q] pattern %q: %v", eco, pat, err)
			}
		}
	}
}

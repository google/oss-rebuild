// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package apiservice

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-billy/v5/memfs"
	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/google/oss-rebuild/internal/db"
	"github.com/google/oss-rebuild/internal/gitx/gitxtest"
	"github.com/google/oss-rebuild/internal/httpx/httpxtest"
	"github.com/google/oss-rebuild/internal/verifier"
	"github.com/google/oss-rebuild/pkg/archive"
	"github.com/google/oss-rebuild/pkg/archive/archivetest"
	"github.com/google/oss-rebuild/pkg/attestation"
	"github.com/google/oss-rebuild/pkg/build"
	buildgcb "github.com/google/oss-rebuild/pkg/build/gcb"
	"github.com/google/oss-rebuild/pkg/builddef"
	"github.com/google/oss-rebuild/pkg/gcb"
	"github.com/google/oss-rebuild/pkg/gcb/gcbtest"
	"github.com/google/oss-rebuild/pkg/rebuild/cratesio"
	"github.com/google/oss-rebuild/pkg/rebuild/debian"
	"github.com/google/oss-rebuild/pkg/rebuild/maven"
	"github.com/google/oss-rebuild/pkg/rebuild/meta"
	"github.com/google/oss-rebuild/pkg/rebuild/npm"
	"github.com/google/oss-rebuild/pkg/rebuild/pypi"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/google/oss-rebuild/pkg/rebuild/schema"
	"github.com/google/oss-rebuild/pkg/stabilize"
	"github.com/secure-systems-lab/go-securesystemslib/dsse"
	"google.golang.org/api/cloudbuild/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gopkg.in/yaml.v3"
)

type FakeSigner struct{}

func (FakeSigner) Sign(ctx context.Context, data []byte) ([]byte, error) {
	return []byte("just trust me"), nil
}
func (FakeSigner) KeyID() (string, error) {
	return "fake", nil
}

func TestRebuildPackageServiceUpdateWithoutBundle(t *testing.T) {
	deps := &RebuildPackageDeps{
		HTTPClient:       http.DefaultClient,
		AttestationStore: rebuild.NewFilesystemAssetStore(memfs.New()),
	}
	verdict, err := rebuildPackage(context.Background(), schema.RebuildPackageRequest{
		Ecosystem:     rebuild.CratesIO,
		Package:       "example",
		Version:       "1.0.0",
		Artifact:      "example-1.0.0.crate",
		OverwriteMode: schema.OverwriteServiceUpdate,
	}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if want := "overwrite denied: no attestation to overwrite"; !strings.Contains(verdict.Message, want) {
		t.Fatalf("message = %q, want substring %q", verdict.Message, want)
	}
}

// TODO: Add tests checking that inference properly handles artifacts once we have
// a strategy type that's dependent on artifact.
func TestRebuildPackage(t *testing.T) {
	for _, tc := range []struct {
		name           string
		target         rebuild.Target
		calls          []httpxtest.Call
		strategy       rebuild.Strategy
		file           *bytes.Buffer
		buildDef       *schema.BuildDefinition
		expectedMsg    string
		expectedStatus schema.RebuildStatus
	}{
		{
			name:   "python wheel success",
			target: rebuild.Target{Ecosystem: rebuild.PyPI, Package: "absl-py", Version: "2.0.0", Artifact: "absl_py-2.0.0-py3-none-any.whl"},
			calls: []httpxtest.Call{
				{
					URL: "https://pypi.org/pypi/absl-py/2.0.0/json",
					Response: &http.Response{
						StatusCode: 200,
						Body: httpxtest.Body(`{
              "info": {
                  "name": "absl-py",
                  "version": "2.0.0"
              },
              "urls": [
                  {
                      "filename": "absl_py-2.0.0-py3-none-any.whl",
                      "url": "https://files.pythonhosted.org/packages/01/e4/abcd.../absl_py-2.0.0-py3-none-any.whl"
                  }
              ]
          }`),
					},
				},
				{
					URL: "https://files.pythonhosted.org/packages/01/e4/abcd.../absl_py-2.0.0-py3-none-any.whl",
					Response: &http.Response{
						StatusCode: 200,
						Body: io.NopCloser(must(archivetest.ZipFile([]archive.ZipEntry{
							{FileHeader: &zip.FileHeader{Name: "foo", Modified: time.UnixMilli(0)}, Body: []byte("foo")},
						}))),
					},
				},
			},
			strategy: &pypi.PureWheelBuild{
				Location: rebuild.Location{Repo: "foo", Ref: "aaaabbbbccccddddeeeeaaaabbbbccccddddeeee", Dir: "foo"},
			},
			file: must(archivetest.ZipFile([]archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "foo", Modified: time.UnixMilli(0)}, Body: []byte("foo")},
			})),
			expectedStatus: schema.RebuildStatusSuccess,
		},
		{
			name:   "python wheel mismatch",
			target: rebuild.Target{Ecosystem: rebuild.PyPI, Package: "absl-py", Version: "2.0.0", Artifact: "absl_py-2.0.0-py3-none-any.whl"},
			calls: []httpxtest.Call{
				{
					URL: "https://pypi.org/pypi/absl-py/2.0.0/json",
					Response: &http.Response{
						StatusCode: 200,
						Body: httpxtest.Body(`{
              "info": {
                  "name": "absl-py",
                  "version": "2.0.0"
              },
              "urls": [
                  {
                      "filename": "absl_py-2.0.0-py3-none-any.whl",
                      "url": "https://files.pythonhosted.org/packages/01/e4/abcd.../absl_py-2.0.0-py3-none-any.whl"
                  }
              ]
          }`),
					},
				},
				{
					URL: "https://files.pythonhosted.org/packages/01/e4/abcd.../absl_py-2.0.0-py3-none-any.whl",
					Response: &http.Response{
						StatusCode: 200,
						Body: io.NopCloser(must(archivetest.ZipFile([]archive.ZipEntry{
							{FileHeader: &zip.FileHeader{Name: "totally-not-foo"}, Body: []byte("not-in-the-least-foo")},
						}))),
					},
				},
			},
			strategy: &pypi.PureWheelBuild{
				Location: rebuild.Location{Repo: "foo", Ref: "aaaabbbbccccddddeeeeaaaabbbbccccddddeeee", Dir: "foo"},
			},
			file: must(archivetest.ZipFile([]archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "foo", Modified: time.UnixMilli(0)}, Body: []byte("foo")},
			})),
			expectedMsg:    "rebuild content mismatch",
			expectedStatus: schema.RebuildStatusFailure,
		},
		{
			name:   "rust crate success",
			target: rebuild.Target{Ecosystem: rebuild.CratesIO, Package: "serde", Version: "1.0.150", Artifact: "serde-1.0.150.crate"},
			calls: []httpxtest.Call{
				{
					URL: "https://crates.io/api/v1/crates/serde/1.0.150/download",
					Response: &http.Response{
						StatusCode: 200,
						Body: io.NopCloser(must(archivetest.TgzFile([]archive.TarEntry{
							{Header: &tar.Header{Name: "foo"}, Body: []byte("foo")},
						}))),
					},
				},
			},
			strategy: &cratesio.CratesIOCargoPackage{
				Location:    rebuild.Location{Repo: "foo", Ref: "aaaabbbbccccddddeeeeaaaabbbbccccddddeeee", Dir: "foo"},
				RustVersion: "1.65.0",
			},
			file: must(archivetest.TgzFile([]archive.TarEntry{
				{Header: &tar.Header{Name: "foo"}, Body: []byte("foo")},
			})),
			expectedStatus: schema.RebuildStatusSuccess,
		},
		{
			name:   "npm package success",
			target: rebuild.Target{Ecosystem: rebuild.NPM, Package: "express", Version: "4.18.2", Artifact: "express-4.18.2.tgz"},
			calls: []httpxtest.Call{
				{
					URL: "https://registry.npmjs.org/express/4.18.2",
					Response: &http.Response{
						StatusCode: 200,
						Body:       httpxtest.Body(`{"name":"express","dist-tags":{"latest":"4.18.2"},"dist":{"tarball":"https://registry.npmjs.org/express/-/express-4.18.2.tgz"}}`),
					},
				},
				{
					URL: "https://registry.npmjs.org/express/-/express-4.18.2.tgz",
					Response: &http.Response{
						StatusCode: 200,
						Body: io.NopCloser(must(archivetest.TgzFile([]archive.TarEntry{
							{Header: &tar.Header{Name: "foo"}, Body: []byte("foo")},
						}))),
					},
				},
			},
			strategy: &npm.NPMPackBuild{
				Location:   rebuild.Location{Repo: "foo", Ref: "aaaabbbbccccddddeeeeaaaabbbbccccddddeeee", Dir: "foo"},
				NPMVersion: "8.12.1",
			},
			file: must(archivetest.TgzFile([]archive.TarEntry{
				{Header: &tar.Header{Name: "foo"}, Body: []byte("foo")},
			})),
			expectedStatus: schema.RebuildStatusSuccess,
		},
		{
			name:   "deb binary-only release success",
			target: rebuild.Target{Ecosystem: rebuild.Debian, Package: "main/xz-utils", Version: "5.2.4-1+b1", Artifact: "xz-utils_5.2.4-1+b1_amd64.deb"},
			calls: []httpxtest.Call{
				{
					URL: "https://snapshot.debian.org/mr/package/xz-utils/5.2.4-1/binfiles/xz-utils/5.2.4-1+b1?fileinfo=1",
					Response: &http.Response{
						StatusCode: 200,
						Body:       httpxtest.Body(`{"fileinfo":{"deadbeef":[{"archive_name":"debian","name":"xz-utils_5.2.4-1+b1_amd64.deb"}]},"result":[{"architecture":"amd64","hash":"deadbeef"}]}`),
					},
				},
				{
					URL: "https://snapshot.debian.org/file/deadbeef",
					Response: &http.Response{
						StatusCode: 200,
						Body:       httpxtest.Body("deb_contents"),
					},
				},
				{
					URL: "https://deb.debian.org/debian/pool/main/x/xz-utils/xz-utils_5.2.4-1.dsc",
					Response: &http.Response{
						StatusCode: 200,
						Body: httpxtest.Body(`-----BEGIN PGP SIGNED MESSAGE-----
Hash: SHA256

Format: 3.0 (quilt)
Source: xz-utils
Binary: bin-a, bin-b, xz-utils
Build-Depends: debhelper (>= 8.9.0), autopoint | gettext (<< 0.18-1)
Build-Depends-Indep: doxygen
Package-List:
 liblzma-dev deb libdevel optional arch=any
 liblzma-doc deb doc optional arch=all
Files:
 003e4d0b1b1899fc6e3000b24feddf7c 1053868 xz-utils_5.2.4.orig.tar.xz
 e475651d39fac8c38ff1460c1d92fc2e 879 xz-utils_5.2.4.orig.tar.xz.asc
 5d018428dac6a83f00c010f49c51836e 135296 xz-utils_5.2.4-1.debian.tar.xz

-----BEGIN PGP SIGNATURE-----

iQJHBAEBCAAxFiEEUh5Y8X6W1xKqD/EC38Zx7rMz+iUFAlxOW5QTHGpybmllZGVy
RLpmHHG1JOVdOA==
=WDR2
-----END PGP SIGNATURE-----`,
						),
					},
				},
			},
			strategy: &debian.DebianPackage{
				DSC: debian.FileWithChecksum{
					URL: "https://deb.debian.org/debian/pool/main/x/xz-utils/xz-utils_5.2.4-1.dsc",
					MD5: "",
				},
				Orig: debian.FileWithChecksum{
					URL: "https://deb.debian.org/debian/pool/main/x/xz-utils/xz-utils_5.2.4.orig.tar.xz",
					MD5: "003e4d0b1b1899fc6e3000b24feddf7c",
				},
				Debian: debian.FileWithChecksum{
					URL: "https://deb.debian.org/debian/pool/main/x/xz-utils/xz-utils_5.2.4-1.debian.tar.xz",
					MD5: "5d018428dac6a83f00c010f49c51836e",
				},
				Requirements: []string{"debhelper", "autopoint", "doxygen"},
			},
			file:           bytes.NewBuffer([]byte("deb_contents")),
			expectedStatus: schema.RebuildStatusSuccess,
		},
		{
			name:   "deb native package success",
			target: rebuild.Target{Ecosystem: rebuild.Debian, Package: "main/xz-utils", Version: "5.2.4", Artifact: "xz-utils_5.2.4_amd64.deb"},
			calls: []httpxtest.Call{
				{
					URL: "https://snapshot.debian.org/mr/package/xz-utils/5.2.4/binfiles/xz-utils/5.2.4?fileinfo=1",
					Response: &http.Response{
						StatusCode: 200,
						Body:       httpxtest.Body(`{"fileinfo":{"deadbeef":[{"archive_name":"debian","name":"xz-utils_5.2.4_amd64.deb"}]},"result":[{"architecture":"amd64","hash":"deadbeef"}]}`),
					},
				},
				{
					URL: "https://snapshot.debian.org/file/deadbeef",
					Response: &http.Response{
						StatusCode: 200,
						Body:       httpxtest.Body("deb_contents"),
					},
				},
				{
					URL: "https://deb.debian.org/debian/pool/main/x/xz-utils/xz-utils_5.2.4.dsc",
					Response: &http.Response{
						StatusCode: 200,
						Body: httpxtest.Body(`-----BEGIN PGP SIGNED MESSAGE-----
Hash: SHA256

Format: 3.0 (quilt)
Source: xz-utils
Binary: bin-a, bin-b, xz-utils
Build-Depends: debhelper (>= 8.9.0), autopoint | gettext (<< 0.18-1)
Build-Depends-Indep: doxygen
Package-List:
 liblzma-dev deb libdevel optional arch=any
 liblzma-doc deb doc optional arch=all
Files:
 003e4d0b1b1899fc6e3000b24feddf7c 1053868 xz-utils_5.2.4.tar.xz

-----BEGIN PGP SIGNATURE-----

iQJHBAEBCAAxFiEEUh5Y8X6W1xKqD/EC38Zx7rMz+iUFAlxOW5QTHGpybmllZGVy
RLpmHHG1JOVdOA==
=WDR2
-----END PGP SIGNATURE-----`,
						),
					},
				},
			},
			strategy: &debian.DebianPackage{
				DSC: debian.FileWithChecksum{
					URL: "https://deb.debian.org/debian/pool/main/x/xz-utils/xz-utils_5.2.4-1.dsc",
					MD5: "",
				},
				Native: debian.FileWithChecksum{
					URL: "https://deb.debian.org/debian/pool/main/x/xz-utils/xz-utils_5.2.4.tar.xz",
					MD5: "003e4d0b1b1899fc6e3000b24feddf7c",
				},
				Requirements: []string{"debhelper", "autopoint", "doxygen"},
			},
			file:           bytes.NewBuffer([]byte("deb_contents")),
			expectedStatus: schema.RebuildStatusSuccess,
		},
		{
			name:   "debrebuild success",
			target: rebuild.Target{Ecosystem: rebuild.Debian, Package: "main/xz-utils", Version: "5.2.4", Artifact: "xz-utils_5.2.4_amd64.deb"},
			calls: []httpxtest.Call{
				{
					URL: "https://snapshot.debian.org/mr/package/xz-utils/5.2.4/binfiles/xz-utils/5.2.4?fileinfo=1",
					Response: &http.Response{
						StatusCode: 200,
						Body:       httpxtest.Body(`{"fileinfo":{"deadbeef":[{"archive_name":"debian","name":"xz-utils_5.2.4_amd64.deb"}]},"result":[{"architecture":"amd64","hash":"deadbeef"}]}`),
					},
				},
				{
					URL: "https://snapshot.debian.org/file/deadbeef",
					Response: &http.Response{
						StatusCode: 200,
						Body:       httpxtest.Body("deb_contents"),
					},
				},
				{
					URL: "https://buildinfos.debian.net/buildinfo-pool/x/xz-utils/xz-utils_5.2.4-1_all-amd64-source.buildinfo",
					Response: &http.Response{
						StatusCode: 200,
						Body:       httpxtest.Body("buildinfo content"),
					},
				},
			},
			strategy: &debian.Debrebuild{
				BuildInfo: debian.FileWithChecksum{
					URL: "https://buildinfos.debian.net/buildinfo-pool/x/xz-utils/xz-utils_5.2.4-1_all-amd64-source.buildinfo",
					MD5: "deadcafe",
				},
			},
			file:           bytes.NewBuffer([]byte("deb_contents")),
			expectedStatus: schema.RebuildStatusSuccess,
		},
		{
			name:   "deb guess epoch 1 on fileinfo not found",
			target: rebuild.Target{Ecosystem: rebuild.Debian, Package: "main/xz-utils", Version: "5.2.4", Artifact: "xz-utils_5.2.4_amd64.deb"},
			calls: []httpxtest.Call{
				{
					URL: "https://snapshot.debian.org/mr/package/xz-utils/5.2.4/binfiles/xz-utils/5.2.4?fileinfo=1",
					Response: &http.Response{
						Status:     "404 Not Found",
						StatusCode: 404,
						Body:       httpxtest.Body(`404 Not Found`),
					},
				},
				{
					URL: "https://snapshot.debian.org/mr/package/xz-utils/1:5.2.4/binfiles/xz-utils/1:5.2.4?fileinfo=1",
					Response: &http.Response{
						StatusCode: 200,
						Body:       httpxtest.Body(`{"fileinfo":{"deadbeef":[{"archive_name":"debian","name":"xz-utils_5.2.4_amd64.deb"}]},"result":[{"architecture":"amd64","hash":"deadbeef"}]}`),
					},
				},
				{
					URL: "https://snapshot.debian.org/file/deadbeef",
					Response: &http.Response{
						StatusCode: 200,
						Body:       httpxtest.Body("deb_contents"),
					},
				},
				{
					URL: "https://deb.debian.org/debian/pool/main/x/xz-utils/xz-utils_5.2.4.dsc",
					Response: &http.Response{
						StatusCode: 200,
						Body: httpxtest.Body(`-----BEGIN PGP SIGNED MESSAGE-----
Hash: SHA256

Format: 3.0 (quilt)
Source: xz-utils
Binary: bin-a, bin-b, xz-utils
Build-Depends: debhelper (>= 8.9.0), autopoint | gettext (<< 0.18-1)
Build-Depends-Indep: doxygen
Package-List:
 liblzma-dev deb libdevel optional arch=any
 liblzma-doc deb doc optional arch=all
Files:
 003e4d0b1b1899fc6e3000b24feddf7c 1053868 xz-utils_5.2.4.tar.xz

-----BEGIN PGP SIGNATURE-----

iQJHBAEBCAAxFiEEUh5Y8X6W1xKqD/EC38Zx7rMz+iUFAlxOW5QTHGpybmllZGVy
RLpmHHG1JOVdOA==
=WDR2
-----END PGP SIGNATURE-----`,
						),
					},
				},
			},
			strategy: &debian.DebianPackage{
				DSC: debian.FileWithChecksum{
					URL: "https://deb.debian.org/debian/pool/main/x/xz-utils/xz-utils_5.2.4-1.dsc",
					MD5: "",
				},
				Native: debian.FileWithChecksum{
					URL: "https://deb.debian.org/debian/pool/main/x/xz-utils/xz-utils_5.2.4.tar.xz",
					MD5: "003e4d0b1b1899fc6e3000b24feddf7c",
				},
				Requirements: []string{"debhelper", "autopoint", "doxygen"},
			},
			file:           bytes.NewBuffer([]byte("deb_contents")),
			expectedStatus: schema.RebuildStatusSuccess,
		},
		{
			name:   "manual build def success",
			target: rebuild.Target{Ecosystem: rebuild.CratesIO, Package: "serde", Version: "1.0.150", Artifact: "serde-1.0.150.crate"},
			calls: []httpxtest.Call{
				{
					URL: "https://crates.io/api/v1/crates/serde/1.0.150/download",
					Response: &http.Response{
						StatusCode: 200,
						Body: io.NopCloser(must(archivetest.TgzFile([]archive.TarEntry{
							{Header: &tar.Header{Name: "foo"}, Body: []byte("foo")},
						}))),
					},
				},
			},
			buildDef: &schema.BuildDefinition{
				StrategyOneOf: &schema.StrategyOneOf{
					CratesIOCargoPackage: &cratesio.CratesIOCargoPackage{
						Location:    rebuild.Location{Repo: "foo", Ref: "aaaabbbbccccddddeeeeaaaabbbbccccddddeeee", Dir: "foo"},
						RustVersion: "1.65.0",
					},
				},
			},
			file: must(archivetest.TgzFile([]archive.TarEntry{
				{Header: &tar.Header{Name: "foo"}, Body: []byte("foo")},
			})),
			expectedStatus: schema.RebuildStatusSuccess,
		},
		{
			name:   "manual build def with custom stabilizer success",
			target: rebuild.Target{Ecosystem: rebuild.CratesIO, Package: "serde", Version: "1.0.150", Artifact: "serde-1.0.150.crate"},
			calls: []httpxtest.Call{
				{
					URL: "https://crates.io/api/v1/crates/serde/1.0.150/download",
					Response: &http.Response{
						StatusCode: 200,
						Body: io.NopCloser(must(archivetest.TgzFile([]archive.TarEntry{
							{Header: &tar.Header{Name: "foo"}, Body: []byte("foo")},
						}))),
					},
				},
			},
			buildDef: &schema.BuildDefinition{
				StrategyOneOf: &schema.StrategyOneOf{
					CratesIOCargoPackage: &cratesio.CratesIOCargoPackage{
						Location:    rebuild.Location{Repo: "foo", Ref: "aaaabbbbccccddddeeeeaaaabbbbccccddddeeee", Dir: "foo"},
						RustVersion: "1.65.0",
					},
				},
				CustomStabilizers: []stabilize.CustomStabilizerEntry{
					{
						Config: stabilize.CustomStabilizerConfigOneOf{
							ExcludePath: &stabilize.ExcludePath{Paths: []string{"foo"}},
						},
						Reason: "too much foo",
					},
				},
			},
			file: must(archivetest.TgzFile([]archive.TarEntry{
				{Header: &tar.Header{Name: "foo"}, Body: []byte("foo")},
			})),
			expectedStatus: schema.RebuildStatusSuccess,
		},
		{
			name:   "location hint build def uses inference",
			target: rebuild.Target{Ecosystem: rebuild.CratesIO, Package: "serde", Version: "1.0.150", Artifact: "serde-1.0.150.crate"},
			calls: []httpxtest.Call{
				{
					URL: "https://crates.io/api/v1/crates/serde/1.0.150/download",
					Response: &http.Response{
						StatusCode: 200,
						Body: io.NopCloser(must(archivetest.TgzFile([]archive.TarEntry{
							{Header: &tar.Header{Name: "foo"}, Body: []byte("foo")},
						}))),
					},
				},
			},
			// The build def only carries a LocationHint, so inference still runs and
			// returns the full strategy below; provenance is therefore "inferred".
			buildDef: &schema.BuildDefinition{
				StrategyOneOf: &schema.StrategyOneOf{
					LocationHint: &rebuild.LocationHint{
						Location: rebuild.Location{Repo: "foo", Ref: "aaaabbbbccccddddeeeeaaaabbbbccccddddeeee", Dir: "foo"},
					},
				},
			},
			strategy: &cratesio.CratesIOCargoPackage{
				Location:    rebuild.Location{Repo: "foo", Ref: "aaaabbbbccccddddeeeeaaaabbbbccccddddeeee", Dir: "foo"},
				RustVersion: "1.65.0",
			},
			file: must(archivetest.TgzFile([]archive.TarEntry{
				{Header: &tar.Header{Name: "foo"}, Body: []byte("foo")},
			})),
			expectedStatus: schema.RebuildStatusSuccess,
		},
		{
			name:   "maven jar success",
			target: rebuild.Target{Ecosystem: rebuild.Maven, Package: "com.google.guava:guava", Version: "33.4.8-jre", Artifact: "guava-33.4.8-jre.jar"},
			calls: []httpxtest.Call{
				{
					URL: "https://repo1.maven.org/maven2/com/google/guava/guava/33.4.8-jre/guava-33.4.8-jre.jar",
					Response: &http.Response{
						StatusCode: 200,
						Body: io.NopCloser(must(archivetest.ZipFile([]archive.ZipEntry{
							{FileHeader: &zip.FileHeader{Name: "com/example/Foo.class"}, Body: []byte{0xCA, 0xFE, 0xBA, 0xBE, 0x00, 0x00, 0x00, 0x40}},
							{FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"}, Body: []byte("Manifest-Version: 1.0\nBuild-Jdk: 11.0.2\n\n")}},
						))),
					},
				},
			},
			strategy: &maven.MavenBuild{
				Location:   rebuild.Location{Repo: "https://github.com/google/guava", Ref: "abcdabcdabcdabcdabcdabcdabcdabcdabcdabcd", Dir: "."},
				JDKVersion: "11.0.2",
			},
			file: must(archivetest.ZipFile([]archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "com/example/Foo.class"}, Body: []byte{0xCA, 0xFE, 0xBA, 0xBE, 0x00, 0x00, 0x00, 0x40}},
				// checks for stabilize too
				{FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"}, Body: []byte("Manifest-Version: 1.0\n\n")}},
			)),
			expectedStatus: schema.RebuildStatusSuccess,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var d RebuildPackageDeps
			d.HTTPClient = &httpxtest.MockClient{
				Calls:        tc.calls,
				URLValidator: httpxtest.NewURLValidator(t),
			}
			d.Signer = must(dsse.NewEnvelopeSigner(&FakeSigner{}))
			mfs := memfs.New()
			afs := must(mfs.Chroot("attestations"))
			d.AttestationStore = rebuild.NewFilesystemAssetStore(afs)
			d.DebugStoreBuilder = func(ctx context.Context) (rebuild.AssetStore, error) {
				return rebuild.NewFilesystemAssetStore(must(mfs.Chroot("debug-metadata"))), nil
			}
			remoteMetadata := rebuild.NewFilesystemAssetStore(must(mfs.Chroot("remote-metadata")))
			d.RemoteMetadataStoreBuilder = func(ctx context.Context, id string) (rebuild.LocatableAssetStore, error) {
				return remoteMetadata, nil
			}
			d.LocalMetadataStore = rebuild.NewFilesystemAssetStore(must(mfs.Chroot("local-metadata")))
			d.Attempts = db.NewMemoryAttempts()
			buildSteps := []*cloudbuild.BuildStep{
				{Name: "gcr.io/foo/bar", Script: "./bar"},
			}
			gcbclient := &gcbtest.MockClient{
				CreateBuildFunc: func(ctx context.Context, project string, build *cloudbuild.Build) (*cloudbuild.Operation, error) {
					c := must(remoteMetadata.Writer(ctx, rebuild.RebuildAsset.For(tc.target)))
					defer func() { must1(c.Close()) }()
					must(c.Write(tc.file.Bytes()))
					return &cloudbuild.Operation{
						Name: "operations/build-id",
						Done: false,
						Metadata: must(json.Marshal(cloudbuild.BuildOperationMetadata{Build: &cloudbuild.Build{
							Id:     "build-id",
							Status: "QUEUED",
							Steps:  buildSteps,
						}})),
					}, nil
				},
				WaitForOperationFunc: func(ctx context.Context, op *cloudbuild.Operation) (*cloudbuild.Operation, error) {
					return &cloudbuild.Operation{
						Name: "operations/build-id",
						Done: true,
						Metadata: must(json.Marshal(cloudbuild.BuildOperationMetadata{Build: &cloudbuild.Build{
							Id:         "build-id",
							Status:     "SUCCESS",
							StartTime:  "2024-05-08T15:00:00Z",
							FinishTime: "2024-05-08T15:23:00Z",
							Steps:      buildSteps,
							Results:    &cloudbuild.Results{BuildStepImages: []string{"sha256:abcd"}},
						}})),
					}, nil
				},
			}
			var err error
			d.Executor = must(buildgcb.NewExecutor(buildgcb.ExecutorConfig{
				Project:        "foo-project",
				ServiceAccount: "foo-role",
				Planner: buildgcb.NewPlanner(buildgcb.PlannerConfig{
					ServiceAccount:  "foo-role",
					AllowPrivileged: true,
				}),
				LogsBucket: "foo-logs-bucket",
				LogsClientFunc: func(bucket string) gcb.LogsClient {
					return &gcbtest.MockLogsClient{
						ReadBuildLogsFunc: func(ctx context.Context, buildID string) (io.ReadCloser, error) {
							return io.NopCloser(bytes.NewBufferString("BUILD LOG\n")), nil
						},
						ReadStepLogsFunc: func(ctx context.Context, buildID string, stepIndex int) (io.ReadCloser, error) {
							return io.NopCloser(bytes.NewBuffer(nil)), nil
						},
					}
				},
				Client: gcbclient,
			}))
			d.PrebuildConfig.Bucket = "foo-prebuild-bucket"
			tempDir := must(os.MkdirTemp("", "test-*"))
			defer os.RemoveAll(tempDir)
			var gfs osfs.BoundOS
			d.BuildDefRepo = rebuild.Location{
				Repo: "file://" + tempDir,
				Ref:  plumbing.Master.String(),
				Dir:  ".",
			}
			d.ServiceRepo = rebuild.Location{
				Repo: "https://github.internal/foo/repo",
				Ref:  plumbing.Main.String(),
				Dir:  ".",
			}
			d.OverwriteAttestations = false
			d.InferStub = func(context.Context, schema.InferenceRequest) (*schema.StrategyOneOf, error) {
				oneof := schema.NewStrategyOneOf(tc.strategy)
				must(oneof.Strategy())
				return &oneof, nil
			}
			d.InferVersionStub = func(context.Context, schema.VersionRequest) (*schema.VersionResponse, error) {
				return &schema.VersionResponse{Version: "test-infer-v1"}, nil
			}
			if tc.buildDef != nil {
				defPath := must(builddef.NewFilesystemBuildDefinitionSet(memfs.New()).Path(ctx, tc.target))
				relpath := defPath[1:]
				buildDef := string(must(yaml.Marshal(tc.buildDef)))
				commits := []gitxtest.Commit{
					{Files: gitxtest.FileContent{relpath: buildDef}},
				}
				must(gitxtest.CreateRepo(commits, &gitxtest.RepositoryOptions{
					Worktree: must(gfs.Chroot(tempDir)),
					Storer:   filesystem.NewStorage(must(gfs.Chroot(path.Join(tempDir, ".git"))), cache.NewObjectLRUDefault()),
				}))
			}

			req := schema.RebuildPackageRequest{
				Ecosystem:         tc.target.Ecosystem,
				Package:           tc.target.Package,
				Version:           tc.target.Version,
				Artifact:          tc.target.Artifact,
				ID:                "test-run",
				UseRepoDefinition: tc.buildDef != nil,
			}
			verdict, err := RebuildPackage(ctx, req, &d)
			if err != nil {
				t.Fatalf("RebuildPackage(): %v", err)
			}

			// Assert attempt was stored correctly
			got, err := d.Attempts.Get(ctx, db.AttemptKey{Target: tc.target, RunID: req.ID})
			if err != nil {
				t.Fatalf("Attempts.Get: %v", err)
			}
			if got.Status != tc.expectedStatus {
				t.Errorf("Status = %s, want %s", got.Status, tc.expectedStatus)
			}
			if got.Started.IsZero() || got.Created.IsZero() {
				t.Errorf("timestamps not set: started=%v created=%v", got.Started, got.Created)
			}
			// Provenance expectations derive from the build def input: an entry
			// with a strategy contributes BuildDefLoc, and inference runs (and
			// stamps its version) unless that strategy was full (non-hint).
			wantDef := tc.buildDef != nil && tc.buildDef.StrategyOneOf != nil
			wantInfer := true
			if wantDef {
				if s, err := tc.buildDef.Strategy(); err == nil {
					if _, isHint := s.(*rebuild.LocationHint); !isHint {
						wantInfer = false
					}
				}
			}
			if got.Provenance == nil {
				t.Error("Provenance not set")
			} else {
				if gotDef := got.Provenance.Definition != nil; gotDef != wantDef {
					t.Errorf("Provenance.Definition set = %v, want %v", gotDef, wantDef)
				}
				if wantDef && got.Provenance.Definition.Ref == "" {
					t.Error("Provenance.Definition.Ref is empty")
				}
				if gotInfer := got.Provenance.Inference != nil; gotInfer != wantInfer {
					t.Errorf("Provenance.Inference set = %v, want %v", gotInfer, wantInfer)
				} else if wantInfer && got.Provenance.Inference.Version != "test-infer-v1" {
					t.Errorf("Provenance.Inference.Version = %q, want %q", got.Provenance.Inference.Version, "test-infer-v1")
				}
			}
			// The mocked GCB build emits no timing step output, so the
			// all-or-nothing build timings record is absent.
			if got.BuildTimings != nil {
				t.Errorf("BuildTimings = %+v, want nil without timing observation", got.BuildTimings)
			}
			// Inference cost is recorded independently of the build timings record.
			if gotInfer := got.Costs != nil && got.Costs.InferenceSeconds > 0; gotInfer != wantInfer {
				t.Errorf("Costs.InferenceSeconds measured = %v, want %v", gotInfer, wantInfer)
			}
			// Every case runs the mocked GCB build, which reports a fixed 23-minute
			// (1380s) window and no explicit SizeHint.
			if got.Costs == nil {
				t.Errorf("Costs not set")
			} else {
				if got.Costs.BuilderSeconds != 1380 {
					t.Errorf("Costs.BuilderSeconds = %v, want 1380", got.Costs.BuilderSeconds)
				}
				if got.Costs.BuilderPool != schema.UnspecifiedSize {
					t.Errorf("Costs.BuilderPool = %q, want unspecified", got.Costs.BuilderPool)
				}
				if got.Costs.ArtifactBytes <= 0 {
					t.Errorf("Costs.ArtifactBytes = %d, want > 0", got.Costs.ArtifactBytes)
				}
				if got.Costs.LogsBytes <= 0 {
					t.Errorf("Costs.LogsBytes = %d, want > 0", got.Costs.LogsBytes)
				}
			}

			if tc.expectedMsg != "" {
				if !strings.Contains(verdict.Message, tc.expectedMsg) {
					t.Fatalf("RebuildPackage(): verdict=%v,want=%s", verdict.Message, tc.expectedMsg)
				}
				return
			}
			if verdict.Message != "" {
				t.Fatalf("RebuildPackage() verdict: %v", verdict.Message)
			}

			dockerfile := must(d.LocalMetadataStore.Reader(ctx, rebuild.DockerfileAsset.For(tc.target)))
			if len(must(io.ReadAll(dockerfile))) == 0 {
				t.Error("Dockerfile empty")
			}
			buildinfo := must(d.LocalMetadataStore.Reader(ctx, rebuild.BuildInfoAsset.For(tc.target)))
			diff := cmp.Diff(
				rebuild.BuildInfo{
					Target:      tc.target,
					BuildID:     "build-id",
					BuildImages: map[string]string{"gcr.io/foo/bar": "sha256:abcd"},
					Steps:       buildSteps,
				},
				mustJSON[rebuild.BuildInfo](buildinfo),
				cmpopts.IgnoreFields(rebuild.BuildInfo{}, "ObliviousID", "Builder", "BuildStart", "BuildEnd"),
			)
			if diff != "" {
				t.Errorf("BuildInfo diff: %s", diff)
			}
			bundle := must(d.AttestationStore.Reader(ctx, rebuild.AttestationBundleAsset.For(tc.target)))
			attestations := mustJSONL[map[string]any](bundle)
			if len(attestations) != 2 {
				t.Errorf("Attestation bundle length: want=2 got=%d", len(attestations))
			}
		})
	}
}

func TestAttemptCosts(t *testing.T) {
	buildStart := time.Date(2024, 5, 8, 15, 0, 0, 0, time.UTC)
	buildEnd := buildStart.Add(23 * time.Minute)
	target := rebuild.Target{Ecosystem: rebuild.PyPI, Package: "absl-py", Version: "2.0.0", Artifact: "absl_py-2.0.0-py3-none-any.whl"}
	for _, tc := range []struct {
		name     string
		verdict  *schema.Verdict
		info     rebuild.BuildInfo
		assets   map[rebuild.AssetType]int
		sizeHint schema.SizeHint
		want     *schema.AttemptCosts
	}{
		{
			name:    "NothingMeasured",
			verdict: &schema.Verdict{Target: target},
			info:    rebuild.BuildInfo{},
			want:    nil,
		},
		{
			name:    "BuilderWindowOnly",
			verdict: &schema.Verdict{Target: target},
			info:    rebuild.BuildInfo{BuildStart: buildStart, BuildEnd: buildEnd},
			want:    &schema.AttemptCosts{BuilderSeconds: 1380},
		},
		{
			name:     "InferAndJumboHint",
			verdict:  &schema.Verdict{Target: target, Timings: rebuild.Timings{Infer: new(4 * time.Second)}},
			info:     rebuild.BuildInfo{BuildStart: buildStart, BuildEnd: buildEnd},
			sizeHint: schema.JumboSize,
			want:     &schema.AttemptCosts{InferenceSeconds: 4, BuilderSeconds: 1380, BuilderPool: schema.JumboSize},
		},
		{
			name:    "StoredAssetSizes",
			verdict: &schema.Verdict{Target: target},
			info:    rebuild.BuildInfo{ObliviousID: "ob-1"},
			assets:  map[rebuild.AssetType]int{rebuild.RebuildAsset: 2048, rebuild.ContainerImageAsset: 4096, rebuild.PostBuildContainerAsset: 1024, rebuild.DebugLogsAsset: 512},
			want:    &schema.AttemptCosts{ArtifactBytes: 2048, ContainerBytes: 5120, LogsBytes: 512},
		},
		{
			name:    "InferWithoutBuilderWindow",
			verdict: &schema.Verdict{Target: target, Timings: rebuild.Timings{Infer: new(7 * time.Second)}},
			info:    rebuild.BuildInfo{},
			want:    &schema.AttemptCosts{InferenceSeconds: 7},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := rebuild.NewFilesystemAssetStoreWithRunID(memfs.New(), tc.info.ObliviousID)
			for at, size := range tc.assets {
				w := must(store.Writer(context.Background(), at.For(target)))
				must(w.Write(bytes.Repeat([]byte("a"), size)))
				if err := w.Close(); err != nil {
					t.Fatalf("writing %s: %v", at, err)
				}
			}
			deps := &RebuildPackageDeps{RemoteMetadataStoreBuilder: func(ctx context.Context, uuid string) (rebuild.LocatableAssetStore, error) {
				return store, nil
			}}
			got := attemptCosts(context.Background(), deps, tc.verdict, tc.info, tc.sizeHint)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("attemptCosts() diff (-want +got):\n%s", diff)
			}
		})
	}
}

func TestGetAgentStrategy(t *testing.T) {
	ctx := context.Background()
	target := rebuild.Target{Ecosystem: rebuild.NPM, Package: "lodash", Version: "4.17.21", Artifact: "lodash-4.17.21.tgz"}
	validStrat := new(schema.NewStrategyOneOf(&npm.NPMPackBuild{
		Location:   rebuild.Location{Repo: "https://github.com/lodash/lodash", Ref: "0123456789abcdef0123456789abcdef01234567"},
		NPMVersion: "10.0.0",
	}))
	privStrat := new(schema.NewStrategyOneOf(&rebuild.ManualStrategy{
		Location: rebuild.Location{Repo: "https://github.com/lodash/lodash", Ref: "0123456789abcdef0123456789abcdef01234567"},
		Requires: rebuild.RequiredEnv{Privileged: true},
		Build:    "npm pack",
	}))
	for _, tc := range []struct {
		name    string
		session schema.AgentSession
		iter    schema.AgentIteration
		wantErr string
	}{
		{
			name:    "ApprovedIterationAccepted",
			session: schema.AgentSession{ID: "s1", Target: target},
			iter: schema.AgentIteration{
				ID:           "it1",
				SessionID:    "s1",
				Status:       schema.AgentIterationStatusSuccess,
				Strategy:     validStrat,
				PolicyResult: &schema.PolicyResult{Status: schema.PolicyStatusApproved},
				AgentVersion: "v0.0.0-20260101000000-0123456789ab",
			},
		},
		{
			name:    "HeldIterationRejected",
			session: schema.AgentSession{ID: "s1", Target: target},
			iter: schema.AgentIteration{
				ID:           "it1",
				SessionID:    "s1",
				Status:       schema.AgentIterationStatusSuccess,
				Strategy:     validStrat,
				PolicyResult: &schema.PolicyResult{Status: schema.PolicyStatusHeld},
			},
			wantErr: "not approved for promotion",
		},
		{
			name:    "PrivilegedStrategyRejected",
			session: schema.AgentSession{ID: "s1", Target: target},
			iter: schema.AgentIteration{
				ID:           "it1",
				SessionID:    "s1",
				Status:       schema.AgentIterationStatusSuccess,
				Strategy:     privStrat,
				PolicyResult: &schema.PolicyResult{Status: schema.PolicyStatusApproved},
			},
			wantErr: "privileged_build",
		},
		{
			name:    "TargetMismatchRejected",
			session: schema.AgentSession{ID: "s1", Target: rebuild.Target{Ecosystem: rebuild.NPM, Package: "other", Version: "1.0.0", Artifact: "other-1.0.0.tgz"}},
			iter: schema.AgentIteration{
				ID:           "it1",
				SessionID:    "s1",
				Status:       schema.AgentIterationStatusSuccess,
				Strategy:     validStrat,
				PolicyResult: &schema.PolicyResult{Status: schema.PolicyStatusApproved},
			},
			wantErr: "target mismatch",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessions := db.NewMemorySessions()
			iterations := db.NewMemoryIterations()
			must1(sessions.Insert(ctx, tc.session))
			must1(iterations.Insert(ctx, tc.iter))
			res, err := getAgentStrategy(ctx, &RebuildPackageDeps{Sessions: sessions, Iterations: iterations}, target, tc.session.ID, tc.iter.ID)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if res == nil || res.Strategy == nil {
				t.Fatalf("unexpected result: res=%+v", res)
			}
			wantAgent := &schema.AgentRun{SessionID: "s1", IterationID: "it1", Version: "v0.0.0-20260101000000-0123456789ab"}
			if diff := cmp.Diff(wantAgent, res.Agent); diff != "" {
				t.Errorf("res.Agent diff (-want +got):\n%s", diff)
			}
		})
	}
}

func TestBuildAndAttestRequiresHTTPClient(t *testing.T) {
	_, err := buildAndAttest(context.Background(), &RebuildPackageDeps{}, rebuild.RegistryMux{}, verifier.Attestor{}, rebuild.Target{}, nil, nil, &schema.AgentRun{SessionID: "s1"}, schema.UnspecifiedSize, true, false, 0, "")
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("err = %v, want FailedPrecondition", err)
	}
}

type fakeBuildExecutor struct {
	build.Executor
	start func(context.Context, rebuild.Input, build.Options) (build.Handle, error)
}

func (f fakeBuildExecutor) Start(ctx context.Context, in rebuild.Input, opts build.Options) (build.Handle, error) {
	return f.start(ctx, in, opts)
}

type fakeBuildHandle struct{ build.Handle }

func (fakeBuildHandle) Wait(context.Context) (build.Result, error) { return build.Result{}, nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRebuildPackageAgentPromotion(t *testing.T) {
	target := rebuild.Target{Ecosystem: rebuild.NPM, Package: "pkg", Version: "1.0.0", Artifact: "pkg-1.0.0.tgz"}
	tgz := must(archivetest.TgzFile([]archive.TarEntry{{Header: &tar.Header{Name: "package/index.js", Size: 1, Mode: 0o644}, Body: []byte("a")}})).Bytes()
	const (
		tarballURL = "https://registry.npmjs.org/pkg/-/pkg-1.0.0.tgz"
		metaJSON   = `{"name":"pkg","version":"1.0.0","dist":{"tarball":"` + tarballURL + `"},"repository":{"type":"git","url":"https://github.com/org/pkg"}}`
		goodNetlog = `{"HTTPRequests":[{"Method":"POST","Scheme":"https","Host":"github.com","Path":"/org/pkg/git-upload-pack"}]}`
		heldNetlog = `{"HTTPRequests":[{"Method":"GET","Scheme":"https","Host":"registry.npmjs.org","Path":"/lodash/-/lodash-4.17.21.tgz"}]}`
	)
	httpClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case "https://registry.npmjs.org/pkg/1.0.0":
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(metaJSON)), Header: http.Header{}}, nil
		case tarballURL:
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(tgz)), Header: http.Header{}}, nil
		default:
			return nil, errors.New("unexpected request: " + r.URL.String())
		}
	})}
	strat := &rebuild.ManualStrategy{
		Location: rebuild.Location{Repo: "https://github.com/org/pkg", Ref: "0123456789abcdef0123456789abcdef01234567"},
		Build:    "npm pack",
	}
	writeAsset := func(ctx context.Context, store rebuild.AssetStore, a rebuild.Asset, data []byte) {
		w := must(store.Writer(ctx, a))
		must(w.Write(data))
		must1(w.Close())
	}
	newDeps := func(ctx context.Context, netlogJSON string) (*RebuildPackageDeps, rebuild.AssetStore, *build.Options) {
		debugStore := rebuild.NewFilesystemAssetStore(memfs.New())
		remoteStore := rebuild.NewFilesystemAssetStore(memfs.New())
		localStore := rebuild.NewFilesystemAssetStore(memfs.New())
		sessions := db.NewMemorySessions()
		iterations := db.NewMemoryIterations()
		must1(sessions.Insert(ctx, schema.AgentSession{ID: "s1", Target: target}))
		must1(iterations.Insert(ctx, schema.AgentIteration{
			ID:           "it1",
			SessionID:    "s1",
			Status:       schema.AgentIterationStatusSuccess,
			Strategy:     new(schema.NewStrategyOneOf(strat)),
			PolicyResult: &schema.PolicyResult{Status: schema.PolicyStatusApproved},
			AgentVersion: "v1",
		}))
		var gotOpts build.Options
		deps := &RebuildPackageDeps{
			HTTPClient:                 httpClient,
			Sessions:                   sessions,
			Iterations:                 iterations,
			Signer:                     must(dsse.NewEnvelopeSigner(&FakeSigner{})),
			AttestationStore:           rebuild.NewFilesystemAssetStore(memfs.New()),
			LocalMetadataStore:         localStore,
			DebugStoreBuilder:          func(context.Context) (rebuild.AssetStore, error) { return debugStore, nil },
			RemoteMetadataStoreBuilder: func(context.Context, string) (rebuild.LocatableAssetStore, error) { return remoteStore, nil },
			PrebuildConfig:             rebuild.PrebuildConfig{Bucket: "prebuild"},
			ServiceRepo:                rebuild.Location{Repo: "https://github.com/google/oss-rebuild", Ref: "main"},
			Executor: fakeBuildExecutor{start: func(ctx context.Context, _ rebuild.Input, opts build.Options) (build.Handle, error) {
				gotOpts = opts
				writeAsset(ctx, remoteStore, rebuild.RebuildAsset.For(target), tgz)
				writeAsset(ctx, remoteStore, rebuild.ProxyNetlogAsset.For(target), []byte(netlogJSON))
				writeAsset(ctx, localStore, rebuild.DockerfileAsset.For(target), []byte("FROM alpine:latest\n"))
				writeAsset(ctx, localStore, rebuild.BuildInfoAsset.For(target), must(json.Marshal(rebuild.BuildInfo{Target: target, BuildID: "b1"})))
				return fakeBuildHandle{}, nil
			}},
		}
		return deps, debugStore, &gotOpts
	}
	assertNetlogCopied := func(t *testing.T, debugStore rebuild.AssetStore, want string) {
		t.Helper()
		r, err := debugStore.Reader(t.Context(), rebuild.ProxyNetlogAsset.For(target))
		if err != nil {
			t.Fatalf("reading debug netlog: %v", err)
		}
		defer r.Close()
		if got := string(must(io.ReadAll(r))); got != want {
			t.Errorf("debug netlog = %q, want %q", got, want)
		}
	}
	t.Run("Approved", func(t *testing.T) {
		ctx := t.Context()
		deps, debugStore, gotOpts := newDeps(ctx, goodNetlog)
		v, err := rebuildPackage(ctx, schema.RebuildPackageRequest{
			Ecosystem:        target.Ecosystem,
			Package:          target.Package,
			Version:          target.Version,
			Artifact:         target.Artifact,
			UseNetworkProxy:  false,
			AgentSessionID:   "s1",
			AgentIterationID: "it1",
		}, deps)
		if err != nil || v.Message != "" {
			t.Fatalf("rebuildPackage() = (%+v, %v), want empty message and nil error", v, err)
		}
		if !gotOpts.UseNetworkProxy {
			t.Error("UseNetworkProxy = false, want true")
		}
		wantAgent := &schema.AgentRun{SessionID: "s1", IterationID: "it1", Version: "v1"}
		if v.Provenance == nil {
			t.Fatal("Provenance = nil, want Agent set")
		}
		if diff := cmp.Diff(wantAgent, v.Provenance.Agent); diff != "" {
			t.Errorf("Provenance.Agent diff (-want +got):\n%s", diff)
		}
		assertNetlogCopied(t, debugStore, goodNetlog)
		bundle := must(deps.AttestationStore.Reader(ctx, rebuild.AttestationBundleAsset.For(target)))
		defer bundle.Close()
		var gotRunID string
		for _, env := range mustJSONL[dsse.Envelope](bundle) {
			var stmt struct {
				Predicate struct {
					BuildDefinition struct {
						BuildType          string                    `json:"buildType"`
						ExternalParameters attestation.RebuildParams `json:"externalParameters"`
					} `json:"buildDefinition"`
				} `json:"predicate"`
			}
			must1(json.Unmarshal(must(env.DecodeB64Payload()), &stmt))
			if stmt.Predicate.BuildDefinition.BuildType == attestation.BuildTypeRebuildV01 {
				gotRunID = stmt.Predicate.BuildDefinition.ExternalParameters.AgentRunID
			}
		}
		if gotRunID != "s1" {
			t.Errorf("attestation agentRunId = %q, want %q", gotRunID, "s1")
		}
	})
	t.Run("Held", func(t *testing.T) {
		ctx := context.WithValue(t.Context(), rebuild.HTTPBasicClientID, httpClient)
		deps, debugStore, _ := newDeps(ctx, heldNetlog)
		a := verifier.Attestor{Store: deps.AttestationStore, Signer: verifier.InTotoEnvelopeSigner{EnvelopeSigner: deps.Signer}}
		_, err := buildAndAttest(ctx, deps, meta.NewRegistryMux(httpClient), a, target, strat, nil, &schema.AgentRun{SessionID: "s1", IterationID: "it1"}, schema.UnspecifiedSize, true, false, 0, "")
		if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "agent promotion held:") {
			t.Fatalf("buildAndAttest() err = %v, want FailedPrecondition with agent promotion held", err)
		}
		assertNetlogCopied(t, debugStore, heldNetlog)
		if _, err := deps.AttestationStore.Reader(ctx, rebuild.AttestationBundleAsset.For(target)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("AttestationStore.Reader() err = %v, want ErrNotExist", err)
		}
	})
}

func mustJSON[T any](r io.Reader) T {
	var t T
	must1(json.NewDecoder(r).Decode(&t))
	return t
}

func mustJSONL[T any](r io.Reader) []T {
	var ts []T
	d := json.NewDecoder(r)
	for d.More() {
		var t T
		must1(d.Decode(&t))
		ts = append(ts, t)
	}
	return ts
}

func must1(err error) {
	if err != nil {
		panic(err)
	}
}

func must[T any](t T, err error) T {
	must1(err)
	return t
}

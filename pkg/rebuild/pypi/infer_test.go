// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package pypi

import (
	"archive/zip"
	"bytes"
	"context"
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/oss-rebuild/internal/gitx"
	"github.com/google/oss-rebuild/internal/gitx/gitxtest"
	"github.com/google/oss-rebuild/internal/httpx/httpxtest"
	"github.com/google/oss-rebuild/pkg/archive"
	"github.com/google/oss-rebuild/pkg/archive/archivetest"
	"github.com/google/oss-rebuild/pkg/rebuild/pypi/platform"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	pypireg "github.com/google/oss-rebuild/pkg/registry/pypi"
	"github.com/msuozzo/go-git2"
)

func TestInferPythonVersion(t *testing.T) {
	preFix := time.Date(2022, time.January, 1, 0, 0, 0, 0, time.UTC)
	postFix := time.Date(2024, time.January, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name         string
		reqs         []string
		registryTime time.Time
		want         string
	}{
		{"pre-fix with no requirements", nil, preFix, "3.11"},
		{"pre-fix unbounded setuptools", []string{"setuptools>=61", "wheel"}, preFix, "3.11"},
		{"pre-fix ceiling above fix", []string{"wheel==0.40.0", "setuptools<=67.7.2"}, preFix, "3.11"},
		{"pre-fix flit", []string{"flit_core==3.9.0", "flit==3.9.0"}, preFix, "3.11"},
		// rsa 4.9: poetry-core 1.0.x stamps "Generator: poetry", so the poetry tool
		// is installed and brings a contemporary setuptools with it.
		{"pre-fix poetry tool", []string{"poetry==1.0.7", "poetry-core>=1.0.0"}, preFix, "3.11"},
		{"post-fix with no requirements", nil, postFix, ""},
		{"post-fix unbounded setuptools", []string{"setuptools>=61", "wheel"}, postFix, ""},
		// requests 2.31.0: a post-fix upload still emitting Platform: UNKNOWN caps
		// setuptools at 57.5.0, which cannot import on 3.12.
		{"post-fix ceiling below fix", []string{"wheel==0.40.0", "setuptools<=57.5.0"}, postFix, "3.11"},
		{"post-fix ceiling above fix", []string{"wheel==0.40.0", "setuptools<=67.7.2"}, postFix, ""},
		{"exclusive bound at fix", []string{"setuptools<66.1.0"}, postFix, "3.11"},
		{"inclusive bound at fix", []string{"setuptools<=66.1.0"}, postFix, ""},
		{"exact pin below fix", []string{"setuptools==58.1.0"}, postFix, "3.11"},
		{"exact pin past fix", []string{"setuptools==70.0.0"}, postFix, ""},
		{"compound constraint", []string{"setuptools>=40.0,<60.0"}, postFix, "3.11"},
		{"case, extras and marker", []string{"SetupTools[core]<60; python_version != '3.3'"}, postFix, "3.11"},
		{"setuptools-scm is not setuptools", []string{"setuptools-scm<6.0"}, postFix, ""},
		{"post-fix flit", []string{"flit_core>=3.2,<4"}, postFix, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := inferPythonVersion(tt.reqs, tt.registryTime); got != tt.want {
				t.Errorf("inferPythonVersion() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestInferRequirements(t *testing.T) {
	bdist := "Wheel-Version: 1.0\nGenerator: bdist_wheel (0.40.0)\nRoot-Is-Purelib: true\nTag: py3-none-any\n"
	modern := "Metadata-Version: 2.1\nName: x\nLicense-File: LICENSE\n"
	tests := []struct {
		name     string
		wheel    string
		metadata string
		want     []string
	}{
		{"bdist_wheel without License-File", bdist, "Metadata-Version: 2.1\nName: x\n", []string{"wheel==0.40.0", "setuptools<=56.2.0"}},
		{"bdist_wheel with Platform UNKNOWN", bdist, modern + "Platform: UNKNOWN\n", []string{"wheel==0.40.0", "setuptools<=57.5.0"}},
		{"bdist_wheel with modern metadata", bdist, modern, []string{"wheel==0.40.0", "setuptools<=67.7.2"}},
		{"setuptools generator pins exactly", "Wheel-Version: 1.0\nGenerator: setuptools (70.0.0)\n", modern, []string{"setuptools==70.0.0"}},
		{"flit generator takes no setuptools", "Wheel-Version: 1.0\nGenerator: flit 3.9.0\n", "Metadata-Version: 2.1\nName: x\n", []string{"flit_core==3.9.0", "flit==3.9.0"}},
		{"pdm-backend generator pins pdm-backend", "Wheel-Version: 1.0\nGenerator: pdm-backend (2.4.4)\n", modern, []string{"pdm-backend==2.4.4"}},
		{"uv generator pins uv-build", "Wheel-Version: 1.0\nGenerator: uv 0.10.0\n", modern, []string{"uv-build==0.10.0"}},
		{"meson generator without version", "Wheel-Version: 1.0\nGenerator: meson\n", modern, []string{}},
		{"meson generator with parenthesized version", "Wheel-Version: 1.0\nGenerator: meson (0.17.1)\n", modern, []string{"meson-python==0.17.1"}},
		{"meson generator with bare version", "Wheel-Version: 1.0\nGenerator: meson 0.17.1\n", modern, []string{"meson-python==0.17.1"}},
		{"scikit-build-core generator with parenthesized version", "Wheel-Version: 1.0\nGenerator: scikit-build-core (0.10.7)\n", modern, []string{"scikit-build-core==0.10.7"}},
		{"scikit-build-core generator with bare version", "Wheel-Version: 1.0\nGenerator: scikit-build-core 0.11.6\n", modern, []string{"scikit-build-core==0.11.6"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			zr := wheelZipReader(t, "testpkg", "1.0", tt.wheel, tt.metadata)
			got, err := inferRequirements("testpkg", "1.0", zr)
			if err != nil {
				t.Fatalf("inferRequirements() error = %v", err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("inferRequirements() diff (-want +got):\n%s", diff)
			}
		})
	}
}

func TestRequirementName(t *testing.T) {
	tests := []struct {
		req  string
		want string
	}{
		{"setuptools", "setuptools"},
		{"setuptools<=67.7.2", "setuptools"},
		{"setuptools; python_version != '3.3'", "setuptools"},
		{"setuptools[core]>=61", "setuptools"},
		{"flit_core==3.7.1", "flit-core"},
		{"Flit.Core==3.7.1", "flit-core"},
		{"setuptools-scm<6.0", "setuptools-scm"},
		{"numpy (>=1.13)", "numpy"},
		{"numpy(>=1.13)", "numpy"},
		{"pip @ https://example.com/pip.zip", "pip"},
		{"pip@https://example.com/pip.zip", "pip"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := requirementName(tt.req); got != tt.want {
			t.Errorf("requirementName(%q) = %q, want %q", tt.req, got, tt.want)
		}
	}
}

func TestRequirementMarker(t *testing.T) {
	tests := []struct {
		req  string
		want string
	}{
		{"numpy", ""},
		{"numpy==1.14.5", ""},
		{"numpy==1.14.5; python_version>='3.7'", "python_version>='3.7'"},
		{"wheel ; sys_platform == 'win32'", "sys_platform == 'win32'"},
		{"cffi~=1.17; platform_python_implementation != 'PyPy' and python_version < '3.14'", "platform_python_implementation != 'PyPy' and python_version < '3.14'"},
		{"foo; platform_version == '@'", "platform_version == '@'"},
		{"pip @ https://example.com/pip.zip;sha1=abc", ""},
		{"pip @ https://example.com/pip.zip;sha1=abc ; python_version >= '3.8'", "python_version >= '3.8'"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := requirementMarker(tt.req); got != tt.want {
			t.Errorf("requirementMarker(%q) = %q, want %q", tt.req, got, tt.want)
		}
	}
}

func TestGetDistInfoDirAcceptsEquivalentNames(t *testing.T) {
	tests := []struct {
		name    string
		pkg     string
		version string
		files   []string
		want    string
	}{
		{
			name:    "exact normalized path",
			pkg:     "friendly-bard",
			version: "1.2.3",
			files: []string{
				"friendly_bard-1.2.3.dist-info/WHEEL",
				"friendly_bard-1.2.3.dist-info/METADATA",
			},
			want: "friendly_bard-1.2.3.dist-info",
		},
		{
			name:    "lowercased historical path",
			pkg:     "128Autograder",
			version: "5.2.3",
			files: []string{
				"128autograder-5.2.3.dist-info/WHEEL",
				"128autograder-5.2.3.dist-info/METADATA",
			},
			want: "128autograder-5.2.3.dist-info",
		},
		{
			name:    "dot and hyphen equivalence",
			pkg:     "Friendly.Bard",
			version: "2.0.0",
			files: []string{
				"friendly_bard-2.0.0.dist-info/WHEEL",
				"friendly_bard-2.0.0.dist-info/METADATA",
			},
			want: "friendly_bard-2.0.0.dist-info",
		},
		{
			name:    "historical uppercase hyphenated path",
			pkg:     "friendly-bard",
			version: "3.1.4",
			files: []string{
				"Friendly-Bard-3.1.4.dist-info/WHEEL",
				"Friendly-Bard-3.1.4.dist-info/METADATA",
			},
			want: "Friendly-Bard-3.1.4.dist-info",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			zr := testZipReader(t, tt.files)
			got, err := getDistInfoDir(tt.pkg, tt.version, zr)
			if err != nil {
				t.Fatalf("getDistInfoDir() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("getDistInfoDir() = %q, want %q", got, tt.want)
			}
		})
	}
}

func testZipReader(t *testing.T, files []string) *zip.Reader {
	t.Helper()

	entries := make([]archive.ZipEntry, 0, len(files))
	for _, name := range files {
		entries = append(entries, archive.ZipEntry{
			FileHeader: &zip.FileHeader{Name: name},
			Body:       []byte("data"),
		})
	}
	buf, err := archivetest.ZipFile(entries)
	if err != nil {
		t.Fatalf("ZipFile(): %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("NewReader(): %v", err)
	}
	return zr
}

func TestMergeRequirements(t *testing.T) {
	tests := []struct {
		name      string
		reqs      []string
		buildReqs []string
		want      []string
	}{
		{
			name:      "appends new packages",
			reqs:      []string{"wheel==0.36.2"},
			buildReqs: []string{"setuptools_scm"},
			want:      []string{"wheel==0.36.2", "setuptools_scm"},
		},
		{
			name:      "existing pin wins over build spec",
			reqs:      []string{"setuptools==57.5.0"},
			buildReqs: []string{"setuptools>=40"},
			want:      []string{"setuptools==57.5.0"},
		},
		{
			name:      "repeats within buildReqs collapse",
			reqs:      []string{},
			buildReqs: []string{"setuptools_scm", "setuptools_scm"},
			want:      []string{"setuptools_scm"},
		},
		{
			name:      "empty requirement ignored",
			reqs:      []string{"wheel"},
			buildReqs: []string{"", "  "},
			want:      []string{"wheel"},
		},
		{
			name:      "marker-qualified variant collapses against pin",
			reqs:      []string{"setuptools==57.5.0"},
			buildReqs: []string{"setuptools; python_version != '3.3'"},
			want:      []string{"setuptools==57.5.0"},
		},
		{
			name:      "extras variant collapses against pin",
			reqs:      []string{"cffi==1.15.0"},
			buildReqs: []string{"cffi[dev]"},
			want:      []string{"cffi==1.15.0"},
		},
		{
			name: "marker variants are all kept",
			reqs: []string{},
			buildReqs: []string{
				"wheel",
				"setuptools",
				"Cython>=0.29.2",
				"numpy==1.13.3; python_version=='3.5'",
				"numpy==1.13.3; python_version=='3.6'",
				"numpy==1.14.5; python_version>='3.7'",
			},
			want: []string{
				"wheel",
				"setuptools",
				"Cython>=0.29.2",
				"numpy==1.13.3; python_version=='3.5'",
				"numpy==1.13.3; python_version=='3.6'",
				"numpy==1.14.5; python_version>='3.7'",
			},
		},
		{
			name: "compound marker variants are all kept",
			reqs: []string{"setuptools==77.0.3"},
			buildReqs: []string{
				"cffi~=1.17; platform_python_implementation != 'PyPy' and python_version < '3.14'",
				"cffi>=2.0.0b; platform_python_implementation != 'PyPy' and python_version >= '3.14'",
				"setuptools>=77.0.0",
			},
			want: []string{
				"setuptools==77.0.3",
				"cffi~=1.17; platform_python_implementation != 'PyPy' and python_version < '3.14'",
				"cffi>=2.0.0b; platform_python_implementation != 'PyPy' and python_version >= '3.14'",
			},
		},
		{
			name:      "unconditional and marker variants are both kept",
			reqs:      []string{},
			buildReqs: []string{"numpy>=1.13", "numpy==1.14.5; python_version>='3.7'"},
			want:      []string{"numpy>=1.13", "numpy==1.14.5; python_version>='3.7'"},
		},
		{
			name:      "repeats of one marker collapse",
			reqs:      []string{},
			buildReqs: []string{"numpy; python_version>='3.7'", "numpy>=1.14; python_version>='3.7'"},
			want:      []string{"numpy; python_version>='3.7'"},
		},
		{
			name:      "all marker variants collapse against pin",
			reqs:      []string{"setuptools<=56.2.0"},
			buildReqs: []string{"setuptools<60; python_version<'3.6'", "setuptools>=61; python_version>='3.6'"},
			want:      []string{"setuptools<=56.2.0"},
		},
		{
			name:      "equivalent name spellings collapse",
			reqs:      []string{"flit_core==3.9.0"},
			buildReqs: []string{"Flit-Core>=3.2", "setuptools_scm", "SetupTools-SCM"},
			want:      []string{"flit_core==3.9.0", "setuptools_scm"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := mergeRequirements(tc.reqs, tc.buildReqs)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("mergeRequirements() diff (-want +got):\n%s", diff)
			}
		})
	}
}

// wheelZipReader builds a wheel with the given WHEEL and METADATA contents so
// inferRequirements can read the Generator line and metadata heuristics.
func wheelZipReader(t *testing.T, pkg, version, wheel, metadata string) *zip.Reader {
	t.Helper()
	dir := expectedDistInfoDir(pkg, version)
	entries := []archive.ZipEntry{
		{FileHeader: &zip.FileHeader{Name: dir + "/WHEEL"}, Body: []byte(wheel)},
		{FileHeader: &zip.FileHeader{Name: dir + "/METADATA"}, Body: []byte(metadata)},
	}
	buf, err := archivetest.ZipFile(entries)
	if err != nil {
		t.Fatalf("ZipFile(): %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("NewReader(): %v", err)
	}
	return zr
}

func TestInferRepo(t *testing.T) {
	target := rebuild.Target{Ecosystem: rebuild.PyPI, Package: "charset-normalizer", Version: "2.0.12", Artifact: "charset_normalizer-2.0.12-py3-none-any.whl"}
	for _, tc := range []struct {
		name  string
		calls []httpxtest.Call
		want  string
	}{
		{
			name: "release links win over the project's",
			calls: []httpxtest.Call{
				{URL: "https://pypi.org/pypi/charset-normalizer/2.0.12/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer","version":"2.0.12","home_page":"https://github.com/ousret/charset_normalizer"}}`)}},
				{URL: "https://pypi.org/pypi/charset-normalizer/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer","project_urls":{"Code":"https://github.com/jawah/charset_normalizer"}}}`)}},
			},
			want: "https://github.com/ousret/charset_normalizer",
		},
		{
			name: "a project source link beats a repository cited in the release description",
			calls: []httpxtest.Call{
				{URL: "https://pypi.org/pypi/charset-normalizer/2.0.12/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer","version":"2.0.12","description":"builds on https://github.com/psf/requests","project_urls":{"Issue Tracker":"https://github.com/ousret/charset_normalizer/issues"}}}`)}},
				{URL: "https://pypi.org/pypi/charset-normalizer/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer","project_urls":{"Source":"https://github.com/jawah/charset_normalizer"}}}`)}},
			},
			want: "https://github.com/jawah/charset_normalizer",
		},
		{
			name: "a release without links falls back to the project",
			calls: []httpxtest.Call{
				{URL: "https://pypi.org/pypi/charset-normalizer/2.0.12/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer","version":"2.0.12"}}`)}},
				{URL: "https://pypi.org/pypi/charset-normalizer/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer","project_urls":{"Code":"https://github.com/jawah/charset_normalizer"}}}`)}},
			},
			want: "https://github.com/jawah/charset_normalizer",
		},
		{
			name: "a link under another name beats a repository cited in the description",
			calls: []httpxtest.Call{
				{URL: "https://pypi.org/pypi/charset-normalizer/2.0.12/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer","version":"2.0.12","description":"builds on https://github.com/psf/requests","project_urls":{"Issue Tracker":"https://github.com/ousret/charset_normalizer/issues"}}}`)}},
				{URL: "https://pypi.org/pypi/charset-normalizer/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer"}}`)}},
			},
			want: "https://github.com/ousret/charset_normalizer",
		},
		{
			name: "a sponsors page in the description is passed over",
			calls: []httpxtest.Call{
				{URL: "https://pypi.org/pypi/charset-normalizer/2.0.12/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer","version":"2.0.12","description":"Sponsor https://github.com/sponsors/ousret or see https://github.com/ousret/charset_normalizer"}}`)}},
				{URL: "https://pypi.org/pypi/charset-normalizer/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer"}}`)}},
			},
			want: "https://github.com/ousret/charset_normalizer",
		},
		{
			name: "a repository named after the package beats the first one cited",
			calls: []httpxtest.Call{
				{URL: "https://pypi.org/pypi/charset-normalizer/2.0.12/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer","version":"2.0.12","description":"Fixes https://github.com/psf/requests/issues/5871. See https://github.com/Ousret/Charset_Normalizer"}}`)}},
				{URL: "https://pypi.org/pypi/charset-normalizer/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer"}}`)}},
			},
			want: "https://github.com/ousret/charset_normalizer",
		},
		{
			name: "a repository named after the package in the description beats a link under another name",
			calls: []httpxtest.Call{
				{URL: "https://pypi.org/pypi/charset-normalizer/2.0.12/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer","version":"2.0.12","description":"See https://github.com/ousret/charset_normalizer","project_urls":{"Changelog":"https://github.com/ousret/changelogs/blob/main/charset.md"}}}`)}},
				{URL: "https://pypi.org/pypi/charset-normalizer/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer"}}`)}},
			},
			want: "https://github.com/ousret/charset_normalizer",
		},
		{
			name: "a repository named after the package with a python suffix still counts",
			calls: []httpxtest.Call{
				{URL: "https://pypi.org/pypi/charset-normalizer/2.0.12/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer","version":"2.0.12","description":"A port of https://github.com/ousret/charset_normalizer","project_urls":{"Changelog":"https://github.com/jawah/charset-normalizer-python/blob/main/CHANGELOG.md"}}}`)}},
				{URL: "https://pypi.org/pypi/charset-normalizer/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer"}}`)}},
			},
			want: "https://github.com/jawah/charset-normalizer-python",
		},
		{
			name: "links under other names are tried in name order",
			calls: []httpxtest.Call{
				{URL: "https://pypi.org/pypi/charset-normalizer/2.0.12/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer","version":"2.0.12","project_urls":{"Tracker":"https://github.com/jawah/charset_normalizer/issues","Bug Reports":"https://github.com/ousret/charset_normalizer/issues"}}}`)}},
				{URL: "https://pypi.org/pypi/charset-normalizer/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(`{"info":{"name":"charset-normalizer"}}`)}},
			},
			want: "https://github.com/ousret/charset_normalizer",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := rebuild.RegistryMux{PyPI: pypireg.HTTPRegistry{Client: &httpxtest.MockClient{Calls: tc.calls, URLValidator: httpxtest.NewURLValidator(t)}}}
			got, err := Rebuilder{}.InferRepo(context.Background(), target, mux)
			if err != nil {
				t.Fatalf("InferRepo() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("InferRepo() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPythonTag(t *testing.T) {
	setuptools := []string{"wheel==0.36.2", "setuptools<=56.2.0"}
	for _, tc := range []struct {
		filename string
		reqs     []string
		want     string
	}{
		{"asn1crypto-1.5.1-py2.py3-none-any.whl", setuptools, "py2.py3"},
		{"google_pasta-0.2.0-py2-none-any.whl", setuptools, "py2"},
		{"dacite-1.9.2-py3-none-any.whl", setuptools, ""},
		{"six-1.16.0-py2.py3-none-any.whl", []string{"flit_core==3.9.0"}, ""},
		{"pkg-1.0.tar.gz", setuptools, ""},
	} {
		if got := pythonTag(tc.filename, tc.reqs); got != tc.want {
			t.Errorf("pythonTag(%q, %v) = %q, want %q", tc.filename, tc.reqs, got, tc.want)
		}
	}
}

func TestInferStrategyLocatedError(t *testing.T) {
	const releaseURL = "https://pypi.org/pypi/test-package/1.0.0/json"
	const wheelURL = "https://files.pythonhosted.org/test_package-1.0.0-py3-none-any.whl"
	release := func(urls string) string {
		return `{"info":{"name":"test-package","version":"1.0.0"},"urls":[` + urls + `]}`
	}
	wheel := `{"filename":"test_package-1.0.0-py3-none-any.whl","url":"` + wheelURL + `","size":9,"upload_time_iso_8601":"2023-01-01T12:00:00.000000Z"}`
	for _, tc := range []struct {
		name        string
		calls       []httpxtest.Call
		noHint      bool // infer the ref, no location hint
		wantLocated bool // the error carries the resolved location
		wantKind    rebuild.FailureKind
	}{
		{
			name: "artifact missing from the release",
			calls: []httpxtest.Call{
				{URL: releaseURL, Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(release(""))}},
			},
		},
		{
			name: "unreadable wheel",
			calls: []httpxtest.Call{
				{URL: releaseURL, Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(release(wheel))}},
				{URL: releaseURL, Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(release(wheel))}},
				{URL: wheelURL, Response: &http.Response{StatusCode: 200, Body: httpxtest.Body("not a zip")}},
			},
			wantLocated: true,
		},
		{
			name: "no ref found",
			calls: []httpxtest.Call{
				{URL: releaseURL, Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(release(wheel))}},
				{URL: releaseURL, Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(release(wheel))}},
				{URL: wheelURL, Response: &http.Response{StatusCode: 200, Body: httpxtest.Body("not a zip")}},
			},
			noHint:      true,
			wantLocated: true,
			wantKind:    rebuild.FailureNoRef,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := must(gitxtest.CreateRepoFromYAML(`commits:
  - id: initial-commit
    files:
      README.md: |
        # test-package
`, nil))
			ref := repo.Commits["initial-commit"].String()
			target := rebuild.Target{Ecosystem: rebuild.PyPI, Package: "test-package", Version: "1.0.0", Artifact: "test_package-1.0.0-py3-none-any.whl"}
			mux := rebuild.RegistryMux{PyPI: pypireg.HTTPRegistry{Client: &httpxtest.MockClient{Calls: tc.calls, URLValidator: httpxtest.NewURLValidator(t)}}}
			rcfg := &rebuild.RepoConfig{Repo: gitx.Repo{Repository: repo.Repository, Storer: repo.Storer}, URI: "https://github.com/test-org/test-package"}
			var hint rebuild.Strategy = &rebuild.LocationHint{Location: rebuild.Location{Repo: rcfg.URI, Ref: ref}}
			if tc.noHint {
				hint = nil
			}
			s, err := Rebuilder{}.InferStrategy(context.Background(), target, mux, rcfg, hint)
			if err == nil {
				t.Fatalf("InferStrategy expected error, got %v", s)
			}
			var located *rebuild.InferenceError
			if errors.As(err, &located) != tc.wantLocated {
				t.Fatalf("located error = %v, want %v: %v", !tc.wantLocated, tc.wantLocated, err)
			}
			if !tc.wantLocated {
				return
			}
			want := rebuild.InferenceErrorDetail{Location: rebuild.Location{Repo: rcfg.URI, Ref: ref}, Published: time.Date(2023, time.January, 1, 12, 0, 0, 0, time.UTC), Kind: tc.wantKind}
			if diff := cmp.Diff(want, located.Detail); diff != "" {
				t.Errorf("located detail diff (-want +got):\n%s", diff)
			}
		})
	}
}

func TestExtractPlatformTag(t *testing.T) {
	tests := []struct {
		name     string
		filename string
		want     string
	}{
		{
			name:     "standard 5-part wheel",
			filename: "foo-1.0.0-cp310-cp310-manylinux_2_17_x86_64.whl",
			want:     "manylinux_2_17_x86_64",
		},
		{
			name:     "6-part wheel with build tag",
			filename: "foo-1.0.0-1-cp310-cp310-manylinux_2_17_x86_64.whl",
			want:     "manylinux_2_17_x86_64",
		},
		{
			name:     "pure wheel",
			filename: "foo-1.0.0-py3-none-any.whl",
			want:     "any",
		},
		{
			name:     "compressed platform tags",
			filename: "foo-2.4.3-cp314-cp314-manylinux_2_27_x86_64.manylinux_2_28_x86_64.whl",
			want:     "manylinux_2_27_x86_64.manylinux_2_28_x86_64",
		},
		{
			name:     "non-wheel",
			filename: "foo-1.0.0.tar.gz",
			want:     "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := extractPlatformTag(tt.filename); got != tt.want {
				t.Errorf("extractPlatformTag(%q) = %q, want %q", tt.filename, got, tt.want)
			}
		})
	}
}

func TestFindPlatformWheel(t *testing.T) {
	artifacts := []pypireg.Artifact{
		{Filename: "foo-1.0.0.tar.gz"},
		{Filename: "foo-1.0.0-py3-none-any.whl"},
		{Filename: "foo-1.0.0-cp310-cp310-win_amd64.whl"},
		{Filename: "foo-1.0.0-cp310-cp310-macosx_11_0_arm64.whl"},
		{Filename: "foo-1.0.0-cp310-cp310-manylinux2014_x86_64.whl"},
	}
	art, err := FindPlatformWheel(artifacts)
	if err != nil {
		t.Fatalf("FindPlatformWheel() error = %v", err)
	}
	if art.Filename != "foo-1.0.0-cp310-cp310-manylinux2014_x86_64.whl" {
		t.Errorf("FindPlatformWheel() = %v, want foo-1.0.0-cp310-cp310-manylinux2014_x86_64.whl", art.Filename)
	}
}

func TestExtractWheelTags(t *testing.T) {
	tests := []struct {
		name     string
		filename string
		want     WheelTags
	}{
		{
			name:     "standard 5-part wheel",
			filename: "foo-1.0.0-cp310-cp310-manylinux_2_17_x86_64.whl",
			want: WheelTags{
				Python:   "cp310",
				ABI:      "cp310",
				Platform: "manylinux_2_17_x86_64",
			},
		},
		{
			name:     "abi3 wheel",
			filename: "cryptography-41.0.0-cp37-abi3-manylinux_2_28_x86_64.whl",
			want: WheelTags{
				Python:   "cp37",
				ABI:      "abi3",
				Platform: "manylinux_2_28_x86_64",
			},
		},
		{
			name:     "6-part wheel with build tag",
			filename: "foo-1.0.0-1-cp310-cp310-manylinux_2_17_x86_64.whl",
			want: WheelTags{
				Python:   "cp310",
				ABI:      "cp310",
				Platform: "manylinux_2_17_x86_64",
			},
		},
		{
			name:     "compressed platform tag set",
			filename: "foo-2.4.3-cp310-cp310-manylinux1_x86_64.manylinux_2_28_x86_64.whl",
			want: WheelTags{
				Python:   "cp310",
				ABI:      "cp310",
				Platform: "manylinux1_x86_64.manylinux_2_28_x86_64",
			},
		},
		{
			name:     "non-wheel",
			filename: "foo-1.0.0.tar.gz",
			want:     WheelTags{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractWheelTags(tt.filename)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("extractWheelTags(%q) diff (-want +got):\n%s", tt.filename, diff)
			}
		})
	}
}

func TestBackendRequirements(t *testing.T) {
	for _, tc := range []struct {
		name string
		reqs []string
		want []string
	}{
		{
			name: "MesonPythonAddsNinja",
			reqs: []string{"meson-python>=0.15.0", "Cython>=3.0.4"},
			want: []string{"ninja"},
		},
		{
			name: "ScikitBuildCoreAddsNinja",
			reqs: []string{"scikit-build-core==0.10.7"},
			want: []string{"ninja"},
		},
		{
			name: "SetuptoolsDoesNotAddNinja",
			reqs: []string{"setuptools>=61", "wheel"},
			want: nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := implicitRequirements(tc.reqs)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("backendRequirements(%v) diff (-want +got):\n%s", tc.reqs, diff)
			}
		})
	}
}

func TestGetGenerator(t *testing.T) {
	for _, tc := range []struct {
		wheel   string
		want    []string
		wantErr bool
	}{
		{wheel: "Wheel-Version: 1.0\nGenerator: hatchling 1.21.1\nRoot-Is-Purelib: true\n", want: []string{"hatchling==1.21.1"}},
		// The Generator line need not come first or second.
		{wheel: "Wheel-Version: 1.0\nRoot-Is-Purelib: true\nTag: py3-none-any\nGenerator: hatchling 1.21.1\n", want: []string{"hatchling==1.21.1"}},
		// The last line need not end in a newline.
		{wheel: "Wheel-Version: 1.0\nGenerator: hatchling 1.21.1", want: []string{"hatchling==1.21.1"}},
		{wheel: "Wheel-Version: 1.0\nGenerator: maturin (1.7.4)\nRoot-Is-Purelib: false\n", want: []string{"maturin==1.7.4"}},
		{wheel: "Wheel-Version: 1.0\nRoot-Is-Purelib: true\nTag: py3-none-any\n", wantErr: true},
	} {
		got, err := getGenerator([]byte(tc.wheel), nil)
		if (err != nil) != tc.wantErr || !cmp.Equal(got, tc.want) {
			t.Errorf("getGenerator(%q) = %v, %v, want %v (error %t)", tc.wheel, got, err, tc.want, tc.wantErr)
		}
	}
}

// testPins is a cibuildwheel pin table with the shapes that inference has to
// handle: a pin whose tag expired before its digest was recorded, and a
// maintenance release of an older major version published after a newer one.
var testPins = platform.CibuildwheelPinTable{
	{
		Version:   "2.0.0",
		Published: time.Date(2021, time.July, 1, 0, 0, 0, 0, time.UTC),
		Commit:    testCommit("4"),
		Images: map[string]platform.PinnedImage{
			platform.ImageManylinux2014X86_64: {Tag: "2021-06-01-expired"},
		},
	},
	{
		Version:   "2.16.2",
		Published: time.Date(2023, time.October, 10, 0, 0, 0, 0, time.UTC),
		Commit:    testCommit("5"),
		Images: map[string]platform.PinnedImage{
			platform.ImageManylinux2014X86_64: {Tag: "2023-10-03-72cdc42", Digest: testDigest("a")},
			platform.ImageManylinux2_28X86_64: {Tag: "2023-10-03-72cdc42", Digest: testDigest("b")},
			platform.ImageMusllinux1_1X86_64:  {Tag: "2023-10-03-72cdc42", Digest: testDigest("c")},
		},
	},
	{
		Version:   "3.4.0",
		Published: time.Date(2026, time.March, 5, 0, 0, 0, 0, time.UTC),
		Commit:    testCommit("6"),
		Images: map[string]platform.PinnedImage{
			platform.ImageManylinux2014X86_64: {Tag: "2026.03.01-1", Digest: testDigest("d")},
			platform.ImageManylinux2_28X86_64: {Tag: "2026.03.01-1", Digest: testDigest("e")},
			platform.ImageMusllinux1_2X86_64:  {Tag: "2026.03.01-1", Digest: testDigest("f")},
		},
	},
	{
		Version:   "2.23.4",
		Published: time.Date(2026, time.March, 15, 0, 0, 0, 0, time.UTC),
		Commit:    testCommit("7"),
		Images: map[string]platform.PinnedImage{
			platform.ImageManylinux2014X86_64: {Tag: "2026.02.20-1", Digest: testDigest("1")},
			platform.ImageManylinux2_28X86_64: {Tag: "2026.02.20-1", Digest: testDigest("2")},
			platform.ImageMusllinux1_2X86_64:  {Tag: "2026.02.20-1", Digest: testDigest("3")},
		},
	},
}

// testDigest returns a well-formed digest made of the character c.
func testDigest(c string) string {
	return "sha256:" + strings.Repeat(c, 64)
}

// testCommit returns a well-formed commit hash made of the character c.
func testCommit(c string) string {
	return strings.Repeat(c, 40)
}

func TestInferBaseImage(t *testing.T) {
	tests := []struct {
		name        string
		platformTag string
		cibwSpecs   []string
		uploaded    time.Time
		want        string
	}{
		{
			name:        "Musllinux",
			platformTag: "musllinux_1_2_x86_64",
			uploaded:    time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC),
			want:        "quay.io/pypa/musllinux_1_2_x86_64:2026.03.01-1@" + testDigest("f"),
		},
		{
			// 2.23.4 was published after 3.4.0 but an unpinned install
			// resolves to the highest version, which pins the newer images.
			name:        "CompressedTagSetAfterMaintenanceRelease",
			platformTag: "manylinux_2_27_x86_64.manylinux_2_28_x86_64",
			uploaded:    time.Date(2026, time.March, 20, 0, 0, 0, 0, time.UTC),
			want:        "quay.io/pypa/manylinux_2_28_x86_64:2026.03.01-1@" + testDigest("e"),
		},
		{
			name:        "DroppedRepository",
			platformTag: "musllinux_1_1_x86_64",
			uploaded:    time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC),
			want:        "quay.io/pypa/musllinux_1_1_x86_64:2023-10-03-72cdc42@" + testDigest("c"),
		},
		{
			name:        "ConfigVersion",
			platformTag: "manylinux2014_x86_64",
			cibwSpecs:   []string{"2.16.2"},
			uploaded:    time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC),
			want:        "quay.io/pypa/manylinux2014_x86_64:2023-10-03-72cdc42@" + testDigest("a"),
		},
		{
			// A version newer than the pin table falls back to the upload time.
			name:        "UnknownConfigVersion",
			platformTag: "musllinux_1_2_x86_64",
			cibwSpecs:   []string{"9.9.9"},
			uploaded:    time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC),
			want:        "quay.io/pypa/musllinux_1_2_x86_64:2026.03.01-1@" + testDigest("f"),
		},
		{
			// A version that does not pin the repository falls back to the
			// upload time, which selects the highest version that does.
			name:        "ConfigVersionWithoutRepository",
			platformTag: "musllinux_1_1_x86_64",
			cibwSpecs:   []string{"3.4.0"},
			uploaded:    time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC),
			want:        "quay.io/pypa/musllinux_1_1_x86_64:2023-10-03-72cdc42@" + testDigest("c"),
		},
		{
			name:        "ExpiredPin",
			platformTag: "manylinux2014_x86_64",
			uploaded:    time.Date(2021, time.August, 1, 0, 0, 0, 0, time.UTC),
			want:        "",
		},
		{
			name:        "BeforeFirstPin",
			platformTag: "manylinux2014_x86_64",
			uploaded:    time.Date(2019, time.January, 1, 0, 0, 0, 0, time.UTC),
			want:        "",
		},
		{
			name:        "UnsupportedArchitecture",
			platformTag: "manylinux2014_aarch64",
			uploaded:    time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC),
			want:        "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := inferBaseImage(testPins, tt.platformTag, tt.uploaded, tt.cibwSpecs...); got != tt.want {
				t.Errorf("inferBaseImage(%q, %v, %v) = %q, want %q", tt.platformTag, tt.uploaded, tt.cibwSpecs, got, tt.want)
			}
		})
	}
}

func TestInferStrategyPlatformWheelSystemDeps(t *testing.T) {
	repo := must(gitxtest.CreateRepoFromYAML(`commits:
  - id: release-commit
    tag: v1.14
    files:
      pyproject.toml: |
        [project]
        name = "pygraphviz"
        version = "1.14"
        [build-system]
        requires = ["setuptools>=61"]
        [[tool.cibuildwheel.overrides]]
        select = "*-manylinux*"
        before-all = "dnf install -y graphviz-devel"
        [[tool.cibuildwheel.overrides]]
        select = "cp313t-manylinux_*"
        before-all = "dnf install -y python3-freethreading-devel"
        [[tool.cibuildwheel.overrides]]
        select = "*-musllinux*"
        before-all = "apk add graphviz-dev"
        [[tool.cibuildwheel.overrides]]
        select = "pp*-musllinux*"
        before-all = "apk add pypy-only-dev"
`, nil))
	tests := []struct {
		name     string
		filename string
		wheelTag string
		soName   string
		want     []string
	}{
		{
			name:     "MusllinuxStandardABI",
			filename: "pygraphviz-1.14-cp310-cp310-musllinux_1_2_x86_64.whl",
			wheelTag: "cp310-cp310-musllinux_1_2_x86_64",
			soName:   "pygraphviz/_graphviz.cpython-310-x86_64-linux-musl.so",
			want:     []string{"graphviz-dev", "so:libcgraph.so.6", "pc:libcgraph"},
		},
		{
			name:     "ManylinuxFreeThreadedABI",
			filename: "pygraphviz-1.14-cp313-cp313t-manylinux_2_28_x86_64.whl",
			wheelTag: "cp313-cp313t-manylinux_2_28_x86_64",
			soName:   "pygraphviz/_graphviz.cpython-313t-x86_64-linux-gnu.so",
			want:     []string{"graphviz-devel", "python3-freethreading-devel", "libcgraph.so.6()(64bit)", "/usr/lib64/libcgraph.so"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wheelURL := "https://files.pythonhosted.org/" + tc.filename
			wheelBuf := must(archivetest.ZipFile([]archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "pygraphviz-1.14.dist-info/WHEEL"},
					Body:       []byte("Wheel-Version: 1.0\nGenerator: setuptools (70.0.0)\nRoot-Is-Purelib: false\nTag: " + tc.wheelTag + "\n"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "pygraphviz-1.14.dist-info/METADATA"},
					Body:       []byte("Metadata-Version: 2.1\nName: pygraphviz\nVersion: 1.14\n"),
				},
				{
					FileHeader: &zip.FileHeader{Name: tc.soName},
					Body:       createTestELF([]string{"libc.so.6", "libcgraph-17278668.so.6.0.0"}, ""),
				},
			}))
			releaseJSON := fmt.Sprintf(`{"info":{"name":"pygraphviz","version":"1.14"},"urls":[{"filename":%q,"url":%q,"size":%d,"upload_time_iso_8601":"2026-05-01T00:00:00Z"}]}`, tc.filename, wheelURL, wheelBuf.Len())
			mux := rebuild.RegistryMux{PyPI: pypireg.HTTPRegistry{Client: &httpxtest.MockClient{
				Calls: []httpxtest.Call{
					{URL: "https://pypi.org/pypi/pygraphviz/1.14/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(releaseJSON)}},
					{URL: "https://pypi.org/pypi/pygraphviz/1.14/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(releaseJSON)}},
					{URL: wheelURL, Response: &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(wheelBuf.Bytes()))}},
				},
				URLValidator: httpxtest.NewURLValidator(t),
			}}}
			rcfg := &rebuild.RepoConfig{Repo: gitx.Repo{Repository: repo.Repository, Storer: repo.Storer}, URI: "https://github.com/pygraphviz/pygraphviz"}
			target := rebuild.Target{Ecosystem: rebuild.PyPI, Package: "pygraphviz", Version: "1.14", Artifact: tc.filename}
			strat, err := Rebuilder{}.InferStrategy(context.Background(), target, mux, rcfg, nil)
			if err != nil {
				t.Fatalf("InferStrategy() unexpected error: %v", err)
			}
			got, ok := strat.(*PlatformWheelBuild)
			if !ok {
				t.Fatalf("InferStrategy() returned %T, want *PlatformWheelBuild", strat)
			}
			if diff := cmp.Diff(tc.want, got.SystemDeps); diff != "" {
				t.Errorf("PlatformWheelBuild.SystemDeps diff (-want +got):\n%s", diff)
			}
		})
	}
}

func TestInferBuildRoot(t *testing.T) {
	repo := must(gitxtest.CreateRepo([]gitxtest.Commit{{ID: "initial-commit", Files: gitxtest.FileContent{
		"src/module.c":        "int answer = 42;\n",
		"include/lib/log.h":   "",
		"include/lib/array.h": "",
	}}}, nil))
	tree := must(must(repo.Repository.CommitObject(git2.Hash(repo.Commits["initial-commit"]))).Tree())
	tests := []struct {
		name             string
		module           []byte
		usesCibuildwheel bool
		want             string
	}{
		{
			name:             "DebugInfo",
			module:           elfWithUnits(compileUnit{Name: "src/module.c", CompDir: "/tmp/build/pkg"}),
			usesCibuildwheel: true,
			want:             "/tmp/build/pkg",
		},
		{
			name:   "StrippedWithRodata",
			module: elfWithRodata("/tmp/build/pkg/src/module.c"),
			want:   "/tmp/build/pkg",
		},
		{
			name:   "Stripped",
			module: elfWithUnits(),
			want:   "",
		},
		{
			name:             "StrippedWithCibuildwheel",
			module:           elfWithUnits(),
			usesCibuildwheel: true,
			want:             "/project",
		},
		{
			name:             "UnmatchedDebugInfoWithCibuildwheel",
			module:           elfWithUnits(compileUnit{Name: "build/__native.c", CompDir: "/project"}),
			usesCibuildwheel: true,
			want:             "/project",
		},
		{
			name:             "UnusableRootWithCibuildwheel",
			module:           elfWithUnits(compileUnit{Name: "src/module.c", CompDir: "/home/runner/my project"}),
			usesCibuildwheel: true,
			want:             "/project",
		},
		{
			name:             "CheckoutRootWithCibuildwheel",
			module:           elfWithUnits(compileUnit{Name: "src/module.c", CompDir: "/src"}),
			usesCibuildwheel: true,
			want:             "",
		},
		{
			name:             "MalformedModuleWithCibuildwheel",
			module:           []byte("\x7fELF\x02\x01"),
			usesCibuildwheel: true,
			want:             "/project",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			zr := readWheel(t, zipEntry("pkg/module.cpython-312-x86_64-linux-gnu.so", string(tt.module)))
			got, _, err := inferBuildPaths(zr, tree, tt.usesCibuildwheel)
			if err != nil {
				t.Fatalf("inferBuildPaths(%t) returned error: %v", tt.usesCibuildwheel, err)
			}
			if got != tt.want {
				t.Errorf("inferBuildPaths(%t) build root = %q, want %q", tt.usesCibuildwheel, got, tt.want)
			}
		})
	}
}

func TestInferBuildEnvPath(t *testing.T) {
	repo := must(gitxtest.CreateRepo([]gitxtest.Commit{{ID: "initial-commit", Files: gitxtest.FileContent{
		"pyproject.toml": "",
	}}}, nil))
	tree := must(must(repo.Repository.CommitObject(git2.Hash(repo.Commits["initial-commit"]))).Tree())
	tests := []struct {
		name    string
		entries []archive.ZipEntry
		want    string
	}{
		{
			name: "DWARFLineTableBuildEnv",
			entries: []archive.ZipEntry{
				zipEntry("pkg/move.cpython-310-x86_64-linux-gnu.so", string(elfWithLineFiles(4,
					"/project",
					"/tmp/build-env-v9c0qwj_/lib/python3.10/site-packages/numpy/_core/include/numpy",
					"__multiarray_api.h",
					"ndarraytypes.h",
				))),
			},
			want: "/tmp/build-env-v9c0qwj_",
		},
		{
			name: "DWARFLineTablePipBuildEnvOverlay",
			entries: []archive.ZipEntry{
				zipEntry("pkg/ext.cpython-311-x86_64-linux-gnu.so", string(elfWithLineFiles(4,
					"/project",
					"/tmp/pip-build-env-zeqt36e6/overlay/lib/python3.11/site-packages/numpy/_core/include/numpy",
					"__multiarray_api.h",
				))),
			},
			want: "/tmp/pip-build-env-zeqt36e6/overlay",
		},
		{
			name: "DWARFLineTablePipBuildEnvNormal",
			entries: []archive.ZipEntry{
				zipEntry("pkg/ext.cpython-311-x86_64-linux-gnu.so", string(elfWithLineFiles(4,
					"/project",
					"/tmp/pip-build-env-zeqt36e6/normal/lib/python3.11/site-packages/numpy/_core/include/numpy",
					"__multiarray_api.h",
				))),
			},
			want: "/tmp/pip-build-env-zeqt36e6/normal",
		},
		{
			name: "BarePipBuildEnvIgnored",
			entries: []archive.ZipEntry{
				zipEntry("pkg/ext.cpython-311-x86_64-linux-gnu.so", string(elfWithLineFiles(4,
					"/project",
					"/tmp/pip-build-env-zeqt36e6/lib/python3.11/site-packages/numpy/_core/include/numpy",
					"__multiarray_api.h",
				))),
			},
			want: "",
		},
		{
			name: "NonRootTmpParentIgnored",
			entries: []archive.ZipEntry{
				zipEntry("pkg/ext.cpython-311-x86_64-linux-gnu.so", string(elfWithUnits(
					compileUnit{Name: "/var/tmp/build-env-abc123/lib/python3.11/site-packages/numpy/x.h", CompDir: "/project"},
					compileUnit{Name: "../../tmp/build-env-abc123/lib/python3.11/site-packages/numpy/x.h", CompDir: "/home/runner/work/pkg"},
				))),
				zipEntry("pkg/other.cpython-311-x86_64-linux-gnu.so", string(elfWithRodata(
					"/home/runner/tmp/pip-build-env-abc123/overlay/lib/x.h",
				))),
			},
			want: "",
		},
		{
			name: "DWARF5ParentRelativeIncludeDir",
			entries: []archive.ZipEntry{
				zipEntry("pkg/ext.cpython-311-x86_64-linux-gnu.so", string(elfWithLineFiles(5,
					"/project/build/cp311",
					"../../../tmp/pip-build-env-zeqt36e6/overlay/lib/python3.11/site-packages/numpy/_core/include/numpy",
					"__multiarray_api.h",
				))),
			},
			want: "/tmp/pip-build-env-zeqt36e6/overlay",
		},
		{
			name: "DWARF5ParentRelativeIncludeDirOutsideTmp",
			entries: []archive.ZipEntry{
				zipEntry("pkg/ext.cpython-311-x86_64-linux-gnu.so", string(elfWithLineFiles(5,
					"/home/runner/work/pkg",
					"../../tmp/build-env-abc123/lib/python3.11/site-packages/numpy",
					"x.h",
				))),
			},
			want: "",
		},
		{
			name: "DWARFCompileUnitName",
			entries: []archive.ZipEntry{
				zipEntry("pkg/ext.cpython-312-x86_64-linux-gnu.so", string(elfWithUnits(
					compileUnit{Name: "/tmp/build-env-ozbs0crl/lib/python3.12/site-packages/mypyc/lib-rt/init.c", CompDir: "/project"},
				))),
			},
			want: "/tmp/build-env-ozbs0crl",
		},
		{
			name: "DWARFRelativeNameUnderTmpCompDir",
			entries: []archive.ZipEntry{
				zipEntry("pkg/ext.cpython-312-x86_64-linux-gnu.so", string(elfWithUnits(
					compileUnit{Name: "build-env-rel123/lib/python3.12/site-packages/mypyc/lib-rt/init.c", CompDir: "/tmp"},
				))),
			},
			want: "/tmp/build-env-rel123",
		},
		{
			name: "MajorityAndPerCompileUnitDeduplication",
			entries: []archive.ZipEntry{
				zipEntry("pkg/a.cpython-312-x86_64-linux-gnu.so", string(elfWithLineFiles(4,
					"/tmp/build-env-aaa111/work",
					"/tmp/build-env-aaa111/lib/python3.12/site-packages/numpy/_core/include/numpy",
					"__multiarray_api.h",
					"ndarraytypes.h",
				))),
				zipEntry("pkg/b.cpython-312-x86_64-linux-gnu.so", string(elfWithUnits(
					compileUnit{Name: "/tmp/build-env-zzz999/lib/python3.12/site-packages/mypyc/lib-rt/init.c", CompDir: "/project"},
					compileUnit{Name: "/tmp/build-env-zzz999/lib/python3.12/site-packages/mypyc/lib-rt/misc_ops.c", CompDir: "/project"},
				))),
			},
			want: "/tmp/build-env-zzz999",
		},
		{
			name: "LexicalTieBreak",
			entries: []archive.ZipEntry{
				zipEntry("pkg/a.cpython-312-x86_64-linux-gnu.so", string(elfWithUnits(
					compileUnit{Name: "/tmp/build-env-bbb222/lib/python3.12/site-packages/mypyc/lib-rt/init.c", CompDir: "/project"},
					compileUnit{Name: "/tmp/build-env-aaa111/lib/python3.12/site-packages/mypyc/lib-rt/init.c", CompDir: "/project"},
				))),
			},
			want: "/tmp/build-env-aaa111",
		},
		{
			name: "RodataRelativePipBuildEnv",
			entries: []archive.ZipEntry{
				zipEntry("pkg/algos.cpython-311-x86_64-linux-gnu.so", string(elfWithRodata(
					"../../tmp/pip-build-env-6nsnua45/overlay/lib/python3.11/site-packages/numpy/__init__.cython-30.pxd",
				))),
			},
			want: "/tmp/pip-build-env-6nsnua45/overlay",
		},
		{
			name: "DWARFTakesPrecedenceOverRodata",
			entries: []archive.ZipEntry{
				zipEntry("pkg/ext.cpython-312-x86_64-linux-gnu.so", string(elfWithUnits(
					compileUnit{Name: "/tmp/build-env-dwarf123/lib/python3.12/site-packages/mypyc/lib-rt/init.c", CompDir: "/project"},
				))),
				zipEntry("pkg/other.cpython-312-x86_64-linux-gnu.so", string(elfWithRodata(
					"/tmp/build-env-rodata99/lib/python3.12/site-packages/numpy/__init__.pxd",
				))),
			},
			want: "/tmp/build-env-dwarf123",
		},
		{
			name: "NoBuildEnvPath",
			entries: []archive.ZipEntry{
				zipEntry("pkg/ext.cpython-312-x86_64-linux-gnu.so", string(elfWithUnits(
					compileUnit{Name: "src/module.c", CompDir: "/project"},
				))),
			},
			want: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, got, err := inferBuildPaths(readWheel(t, tc.entries...), tree, false)
			if err != nil {
				t.Fatalf("inferBuildPaths() returned error: %v", err)
			}
			if got != tc.want {
				t.Errorf("inferBuildPaths() build env path = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInferCythonRequirement(t *testing.T) {
	const importsCython = "from Cython.Build import cythonize\n"
	tests := []struct {
		name    string
		pkg     string
		setupPy string
		module  []byte
		reqs    []string
		want    string
	}{
		{name: "PinnedFromELF", setupPy: importsCython, module: elfWithRodata("_cython_3_2_4"), want: "Cython==3.2.4"},
		{name: "PreRelease", setupPy: importsCython, module: elfWithRodata("_cython_3_0_0a11"), want: "Cython==3.0.0a11"},
		{name: "FeatureSuffix", setupPy: importsCython, module: elfWithRodata("_cython_3_2_9limitednoamsend"), want: "Cython==3.2.9"},
		{name: "NoELFVersion", setupPy: importsCython, module: elfWithRodata("libc.so.6")},
		{name: "NoCythonImport", setupPy: "from setuptools import setup\n", module: elfWithRodata("_cython_3_2_4")},
		{name: "NoSetupPy", module: elfWithRodata("_cython_3_2_4")},
		{name: "CythonAlreadyRequired", setupPy: importsCython, module: elfWithRodata("_cython_3_2_4"), reqs: []string{"setuptools", "Cython>=3"}},
		{name: "FlitCore", setupPy: importsCython, module: elfWithRodata("_cython_3_2_4"), reqs: []string{"setuptools", "flit_core>=3.12,<4"}},
		{name: "CythonItself", pkg: "Cython", setupPy: importsCython, module: elfWithRodata("_cython_3_2_4")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			files := gitxtest.FileContent{"README.md": ""}
			if tc.setupPy != "" {
				files["setup.py"] = tc.setupPy
			}
			repo := must(gitxtest.CreateRepo([]gitxtest.Commit{{ID: "initial", Files: files}}, nil))
			tree := must(must(repo.Repository.CommitObject(git2.Hash(repo.Commits["initial"]))).Tree())
			zr := readWheel(t, zipEntry("pkg/mod.cpython-312-x86_64-linux-gnu.so", string(tc.module)))
			pkg, reqs := "example", []string{"setuptools==80.9.0"}
			if tc.pkg != "" {
				pkg = tc.pkg
			}
			if tc.reqs != nil {
				reqs = tc.reqs
			}
			got, err := inferCythonRequirement(tree, "", pkg, zr, reqs)
			if err != nil {
				t.Fatalf("inferCythonRequirement() returned error: %v", err)
			}
			if got != tc.want {
				t.Errorf("inferCythonRequirement() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInferRustVersion(t *testing.T) {
	// Rust 1.78.0 was the latest stable release on this date.
	uploaded := time.Date(2024, time.June, 1, 0, 0, 0, 0, time.UTC)
	comment := func(entries ...string) []byte {
		return buildELF(elfSection{".comment", elf.SHT_PROGBITS, []byte(strings.Join(entries, "\x00") + "\x00")})
	}
	tests := []struct {
		name   string
		reqs   []string
		module []byte
		want   string
	}{
		{name: "Stamped", reqs: []string{"maturin==1.7.4"}, module: comment("GCC: (GNU) 10.2.1 20210130 (Red Hat 10.2.1-11)", "rustc version 1.75.0 (82e1608df 2023-12-21)"), want: "1.75.0"},
		{name: "SetuptoolsRust", reqs: []string{"setuptools-rust>=1.5"}, module: comment("rustc version 1.75.0 (82e1608df 2023-12-21)"), want: "1.75.0"},
		{name: "Nightly", reqs: []string{"maturin==1.7.4"}, module: comment("rustc version 1.80.0-nightly (ada5e2c7b 2024-05-31)"), want: "nightly-2024-06-01"},
		{name: "UndatedNightlyUsesRelease", reqs: []string{"maturin==1.7.4"}, module: comment("rustc version 1.80.0-nightly"), want: "1.78.0"},
		{name: "BetaUsesRelease", reqs: []string{"maturin==1.7.4"}, module: comment("rustc version 1.80.0-beta.3 (ada5e2c7b 2024-05-31)"), want: "1.78.0"},
		{name: "DistroStamp", reqs: []string{"setuptools-rust>=1.5"}, module: comment("rustc version 1.75.0 (Fedora 1.75.0-1.fc39)"), want: "1.75.0"},
		{name: "UnstampedUsesRelease", reqs: []string{"maturin==1.7.4"}, module: comment("GCC: (GNU) 10.2.1 20210130 (Red Hat 10.2.1-11)"), want: "1.78.0"},
		{name: "NoRust", reqs: []string{"setuptools==80.9.0"}, module: comment("rustc version 1.75.0 (82e1608df 2023-12-21)")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			zr := readWheel(t, zipEntry("pkg/_lib.cpython-312-x86_64-linux-gnu.so", string(tc.module)))
			got, err := inferRustVersion(zr, tc.reqs, uploaded)
			if err != nil {
				t.Fatalf("inferRustVersion() returned error: %v", err)
			}
			if got != tc.want {
				t.Errorf("inferRustVersion() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMaturinTakesTarget(t *testing.T) {
	for _, tc := range []struct {
		reqs []string
		want bool
	}{
		{[]string{"maturin==1.5.0"}, true},
		{[]string{"maturin==1.16.0"}, true},
		{[]string{"maturin==1.4.0"}, false},
		{[]string{"maturin==0.14.17"}, false},
		// An unpinned maturin may resolve to any version.
		{[]string{"maturin>=1.5,<2"}, false},
		{[]string{"setuptools-rust==1.9.0"}, false},
	} {
		if got := maturinTakesTarget(tc.reqs); got != tc.want {
			t.Errorf("maturinTakesTarget(%v) = %t, want %t", tc.reqs, got, tc.want)
		}
	}
}

type testELFOptions struct {
	hasDebug  bool
	hasSymtab bool
}

func createTestELFWithSections(opts testELFOptions) []byte {
	type section struct {
		name    string
		typ     elf.SectionType
		link    uint32
		entsize uint64
		data    []byte
	}
	sections := []section{{name: ".shstrtab", typ: elf.SHT_STRTAB}}
	if opts.hasDebug {
		sections = append(sections, section{name: ".debug_info", typ: elf.SHT_PROGBITS, data: []byte{1, 2, 3, 4}})
	}
	if opts.hasSymtab {
		strtabIdx := uint32(1 + len(sections))
		symSize := binary.Size(elf.Sym64{})
		sections = append(sections,
			section{name: ".strtab", typ: elf.SHT_STRTAB, data: []byte{0}},
			section{name: ".symtab", typ: elf.SHT_SYMTAB, link: strtabIdx, entsize: uint64(symSize), data: make([]byte, symSize)},
		)
	}
	nameOffsets := make([]uint32, len(sections))
	shstrtab := []byte{0}
	for i, s := range sections {
		nameOffsets[i] = uint32(len(shstrtab))
		shstrtab = append(append(shstrtab, s.name...), 0)
	}
	sections[0].data = shstrtab
	headerSize := binary.Size(elf.Header64{})
	var data []byte
	headers := []elf.Section64{{}}
	for i, s := range sections {
		headers = append(headers, elf.Section64{
			Name:      nameOffsets[i],
			Type:      uint32(s.typ),
			Off:       uint64(headerSize + len(data)),
			Size:      uint64(len(s.data)),
			Link:      s.link,
			Addralign: 1,
			Entsize:   s.entsize,
		})
		data = append(data, s.data...)
	}
	header := elf.Header64{
		Type:      uint16(elf.ET_DYN),
		Machine:   uint16(elf.EM_X86_64),
		Version:   uint32(elf.EV_CURRENT),
		Shoff:     uint64(headerSize + len(data)),
		Ehsize:    uint16(headerSize),
		Shentsize: uint16(binary.Size(elf.Section64{})),
		Shnum:     uint16(len(headers)),
		Shstrndx:  1,
	}
	copy(header.Ident[:], elf.ELFMAG)
	header.Ident[elf.EI_CLASS] = byte(elf.ELFCLASS64)
	header.Ident[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
	header.Ident[elf.EI_VERSION] = byte(elf.EV_CURRENT)
	out := must(binary.Append(nil, binary.LittleEndian, header))
	out = append(out, data...)
	return must(binary.Append(out, binary.LittleEndian, headers))
}

func TestInferStripMode(t *testing.T) {
	tests := []struct {
		name          string
		files         map[string]string
		wheel         map[string][]byte
		extraZipFiles []*zip.File
		reqs          []string
		want          StripMode
	}{
		{
			name: "CibuildwheelRepairAuditwheelStrip",
			files: map[string]string{
				"pyproject.toml": `[tool.cibuildwheel]
repair-wheel-command = "auditwheel repair --strip -w {dest_dir} {wheel}"
`,
			},
			wheel: map[string][]byte{
				"pkg/_ext.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: StripModeAuditwheel,
		},
		{
			name: "CibuildwheelRepairCrossStripFull",
			files: map[string]string{
				"pyproject.toml": `[tool.cibuildwheel]
repair-wheel-command = "x86_64-linux-gnu-strip {wheel} && auditwheel repair -w {dest_dir} {wheel}"
`,
			},
			wheel: map[string][]byte{
				"pkg/_ext.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: StripModeAuditwheel,
		},
		{
			name: "WorkflowRepairCommandStripDebug",
			files: map[string]string{
				".github/workflows/ci.yml": `jobs:
  wheels:
    runs-on: ubuntu-latest
    steps:
      - uses: pypa/cibuildwheel@v2.20.0
        env:
          CIBW_REPAIR_WHEEL_COMMAND_LINUX: "strip --strip-debug {wheel} && auditwheel repair -w {dest_dir} {wheel}"
`,
			},
			wheel: map[string][]byte{
				"pkg/_ext.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{hasSymtab: true}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: StripModeDebug,
		},
		{
			name: "CibuildwheelEnvironmentLinkerStripAll",
			files: map[string]string{
				"pyproject.toml": `[tool.cibuildwheel]
environment = { LDFLAGS = "-Wl,--strip-all" }
`,
			},
			wheel: map[string][]byte{
				"pkg/_libs/algos.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{}),
			},
			reqs: []string{"meson-python==0.17.1"},
			want: StripModeLinkerAll,
		},
		{
			name: "CibuildwheelEnvironmentLinkerStripDebug",
			files: map[string]string{
				"pyproject.toml": `[tool.cibuildwheel]
environment = { LDFLAGS = "-Wl,-S" }
`,
			},
			wheel: map[string][]byte{
				"pkg/_ext.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{hasSymtab: true}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: StripModeDebug,
		},
		{
			name: "CibuildwheelOverrideMatchingBuildID",
			files: map[string]string{
				"pyproject.toml": `[[tool.cibuildwheel.overrides]]
select = "cp312-manylinux*"
environment = { LDFLAGS = "-Wl,--strip-all" }
`,
			},
			wheel: map[string][]byte{
				"pkg/_ext.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: StripModeLinkerAll,
		},
		{
			name: "CibuildwheelOverrideOtherBuildIDIgnored",
			files: map[string]string{
				"pyproject.toml": `[[tool.cibuildwheel.overrides]]
select = "cp311-*"
environment = { LDFLAGS = "-Wl,--strip-all" }
`,
			},
			wheel: map[string][]byte{
				"pkg/_ext.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: StripModeAuditwheel,
		},
		{
			name: "CibuildwheelEnvironmentCFLAGSG0WithSymtab",
			files: map[string]string{
				"pyproject.toml": `[tool.cibuildwheel]
environment = "CFLAGS='-O3 -g0 -pipe' LDFLAGS='-fPIC'"
`,
			},
			wheel: map[string][]byte{
				"pkg/_core.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{hasSymtab: true}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: StripModeDebug,
		},
		{
			name: "WorkflowEnvironmentCFLAGSG0WithSymtab",
			files: map[string]string{
				".github/workflows/ci.yml": `jobs:
  wheels:
    runs-on: ubuntu-latest
    steps:
      - uses: pypa/cibuildwheel@v2.20.0
        env:
          CIBW_ENVIRONMENT: CFLAGS='-O3 -g0 -pipe' LDFLAGS='-fPIC'
`,
			},
			wheel: map[string][]byte{
				"pkg/_core.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{hasSymtab: true}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: StripModeDebug,
		},
		{
			name: "WorkflowMacOSOnlyJobIgnored",
			files: map[string]string{
				".github/workflows/ci.yml": `jobs:
  macos:
    runs-on: macos-latest
    steps:
      - uses: pypa/cibuildwheel@v2.20.0
        env:
          CIBW_ENVIRONMENT: CFLAGS='-g0'
`,
			},
			wheel: map[string][]byte{
				"pkg/_core.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{hasSymtab: true}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: "",
		},
		{
			name: "AllExtensionsStrippedFallback",
			wheel: map[string][]byte{
				"grpc/_cython/_cygrpc.cpython-310-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: StripModeAuditwheel,
		},
		{
			name: "MixedDWARFMultiExtensionReturnsEmpty",
			wheel: map[string][]byte{
				"greenlet/_greenlet.cpython-312-x86_64-linux-gnu.so":       createTestELFWithSections(testELFOptions{hasDebug: true, hasSymtab: true}),
				"greenlet/tests/_test_extension.cpython-312-x86_64.so":     createTestELFWithSections(testELFOptions{}),
				"greenlet/tests/_test_extension_cpp.cpython-312-x86_64.so": createTestELFWithSections(testELFOptions{hasDebug: true, hasSymtab: true}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: "",
		},
		{
			name: "RetainedDWARFReturnsEmpty",
			wheel: map[string][]byte{
				"markupsafe/_speedups.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{hasDebug: true, hasSymtab: true}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: "",
		},
		{
			name: "BundledLibsWithSymbolsBlocksAuditwheelStrip",
			wheel: map[string][]byte{
				"pkg/_ext.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{}),
				"pkg.libs/libfoo-12345678.so.1.0.0":        createTestELFWithSections(testELFOptions{hasDebug: true, hasSymtab: true}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: "",
		},
		{
			name: "BundledLibsWithDWARFAllowsLinkerStrip",
			files: map[string]string{
				"pyproject.toml": `[tool.cibuildwheel]
environment = { LDFLAGS = "-Wl,--strip-all" }
`,
			},
			wheel: map[string][]byte{
				"pkg/_ext.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{}),
				"pkg.libs/libfoo-12345678.so.1.0.0":        createTestELFWithSections(testELFOptions{hasDebug: true, hasSymtab: true}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: StripModeLinkerAll,
		},
		{
			name: "OversizedExtensionAbstains",
			wheel: map[string][]byte{
				"pkg/_small.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{}),
			},
			extraZipFiles: []*zip.File{{
				FileHeader: zip.FileHeader{
					Name:               "pkg/_huge.cpython-312-x86_64-linux-gnu.so",
					UncompressedSize64: maxELFFileSize + 1,
				},
			}},
			reqs: []string{"setuptools==70.0.0"},
			want: "",
		},
		{
			name: "DebugAbsentWithSymtabWithoutCIConfigReturnsEmpty",
			wheel: map[string][]byte{
				"charset_normalizer/md.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{hasSymtab: true}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: "",
		},
		{
			name: "ScikitBuildCoreSelfStripsReturnsEmpty",
			wheel: map[string][]byte{
				"ml_dtypes/_ml_dtypes_ext.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{}),
			},
			reqs: []string{"scikit-build-core==0.10.7"},
			want: "",
		},
		{
			name: "SetupPyExplicitStripFlagsReturnsEmpty",
			files: map[string]string{
				"setup.py": `from setuptools import Extension, setup
strip_flags = ["-Wl,--strip-all"]
setup(name="ujson", ext_modules=[Extension("ujson", ["ujson.c"], extra_link_args=strip_flags)])
`,
			},
			wheel: map[string][]byte{
				"ujson.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: "",
		},
		{
			name: "MalformedPyprojectTomlIgnored",
			files: map[string]string{
				"pyproject.toml": "[tool.cibuildwheel\nenvironment = [unterminated\n",
			},
			wheel: map[string][]byte{
				"pkg/_core.cpython-312-x86_64-linux-gnu.so": createTestELFWithSections(testELFOptions{}),
			},
			reqs: []string{"setuptools==70.0.0"},
			want: StripModeAuditwheel,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var repoYAML strings.Builder
			repoYAML.WriteString("commits:\n  - id: c1\n    files:\n      README.md: |\n        hi\n")
			for name, body := range tc.files {
				repoYAML.WriteString("      " + name + ": |\n")
				for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
					repoYAML.WriteString("        " + line + "\n")
				}
			}
			repo := must(gitxtest.CreateRepoFromYAML(repoYAML.String(), nil))
			commit := must(repo.Repository.CommitObject(git2.Hash(repo.Commits["c1"])))
			tree := must(commit.Tree())
			var entries []archive.ZipEntry
			for name, data := range tc.wheel {
				entries = append(entries, archive.ZipEntry{
					FileHeader: &zip.FileHeader{Name: name},
					Body:       data,
				})
			}
			zr := readWheel(t, entries...)
			zr.File = append(zr.File, tc.extraZipFiles...)
			tags := WheelTags{Python: "cp312", ABI: "cp312", Platform: "manylinux_2_17_x86_64"}
			got, err := inferStripMode(zr, tree, "", tags, platform.Glibc, tc.reqs)
			if err != nil {
				t.Fatalf("inferStripMode() unexpected error: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("inferStripMode() diff (-want +got):\n%s", diff)
			}
		})
	}
}

func TestInferStrategyPlatformWheelStripMode(t *testing.T) {
	repo := must(gitxtest.CreateRepoFromYAML(`commits:
  - id: release-commit
    tag: v2.3.3
    files:
      pyproject.toml: |
        [project]
        name = "pandas"
        version = "2.3.3"
        [build-system]
        requires = ["meson-python==0.17.1"]
        [tool.cibuildwheel]
        environment = { LDFLAGS = "-Wl,--strip-all" }
`, nil))
	filename := "pandas-2.3.3-cp312-cp312-manylinux_2_17_x86_64.manylinux2014_x86_64.whl"
	wheelURL := "https://files.pythonhosted.org/" + filename
	wheelBuf := must(archivetest.ZipFile([]archive.ZipEntry{
		{
			FileHeader: &zip.FileHeader{Name: "pandas-2.3.3.dist-info/WHEEL"},
			Body:       []byte("Wheel-Version: 1.0\nGenerator: meson (0.17.1)\nRoot-Is-Purelib: false\nTag: cp312-cp312-manylinux_2_17_x86_64\n"),
		},
		{
			FileHeader: &zip.FileHeader{Name: "pandas-2.3.3.dist-info/METADATA"},
			Body:       []byte("Metadata-Version: 2.1\nName: pandas\nVersion: 2.3.3\n"),
		},
		{
			FileHeader: &zip.FileHeader{Name: "pandas/_libs/algos.cpython-312-x86_64-linux-gnu.so"},
			Body:       createTestELFWithSections(testELFOptions{}),
		},
	}))
	releaseJSON := fmt.Sprintf(`{"info":{"name":"pandas","version":"2.3.3"},"urls":[{"filename":%q,"url":%q,"size":%d,"upload_time_iso_8601":"2025-09-29T00:00:00Z"}]}`, filename, wheelURL, wheelBuf.Len())
	mux := rebuild.RegistryMux{PyPI: pypireg.HTTPRegistry{Client: &httpxtest.MockClient{
		Calls: []httpxtest.Call{
			{URL: "https://pypi.org/pypi/pandas/2.3.3/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(releaseJSON)}},
			{URL: "https://pypi.org/pypi/pandas/2.3.3/json", Response: &http.Response{StatusCode: 200, Body: httpxtest.Body(releaseJSON)}},
			{URL: wheelURL, Response: &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(wheelBuf.Bytes()))}},
		},
		URLValidator: httpxtest.NewURLValidator(t),
	}}}
	rcfg := &rebuild.RepoConfig{Repo: gitx.Repo{Repository: repo.Repository, Storer: repo.Storer}, URI: "https://github.com/pandas-dev/pandas"}
	target := rebuild.Target{Ecosystem: rebuild.PyPI, Package: "pandas", Version: "2.3.3", Artifact: filename}
	strat, err := Rebuilder{}.InferStrategy(context.Background(), target, mux, rcfg, nil)
	if err != nil {
		t.Fatalf("InferStrategy() unexpected error: %v", err)
	}
	got, ok := strat.(*PlatformWheelBuild)
	if !ok {
		t.Fatalf("InferStrategy() returned %T, want *PlatformWheelBuild", strat)
	}
	if diff := cmp.Diff(StripModeLinkerAll, got.StripMode); diff != "" {
		t.Errorf("PlatformWheelBuild.StripMode diff (-want +got):\n%s", diff)
	}
}

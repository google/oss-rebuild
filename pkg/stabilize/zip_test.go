// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package stabilize

import (
	"archive/zip"
	"bytes"
	"io"
	"io/fs"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/oss-rebuild/pkg/archive"
)

func TestStabilizeZip(t *testing.T) {
	testCases := []struct {
		test     string
		input    []*archive.ZipEntry
		expected []*archive.ZipEntry
	}{
		{
			test: "empty",
		},
		{
			test: "single",
			input: []*archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "foo"}, Body: []byte("foo")},
			},
			expected: []*archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "foo", Modified: time.UnixMilli(0)}, Body: []byte("foo")},
			},
		},
		{
			test: "unordered",
			input: []*archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "foo"}, Body: []byte("foo")},
				{FileHeader: &zip.FileHeader{Name: "bar"}, Body: []byte("bar")},
			},
			expected: []*archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "bar", Modified: time.UnixMilli(0)}, Body: []byte("bar")},
				{FileHeader: &zip.FileHeader{Name: "foo", Modified: time.UnixMilli(0)}, Body: []byte("foo")},
			},
		},
		{
			test: "strip-comment",
			input: []*archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "foo", Comment: "bar"}, Body: []byte("foo")},
			},
			expected: []*archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "foo", Modified: time.UnixMilli(0)}, Body: []byte("foo")},
			},
		},
		{
			test: "strip-modified",
			input: []*archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "foo", Modified: time.UnixMilli(1671890378000)}, Body: []byte("foo")},
			},
			expected: []*archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "foo", Modified: time.UnixMilli(0)}, Body: []byte("foo")},
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.test, func(t *testing.T) {
			// Construct zip from tc.input
			var input bytes.Buffer
			{
				zw := zip.NewWriter(&input)
				for _, entry := range tc.input {
					orDie(entry.WriteTo(zw))
				}
				orDie(zw.Close())
			}
			var output bytes.Buffer
			zr := must(zip.NewReader(bytes.NewReader(input.Bytes()), int64(input.Len())))
			err := StabilizeZip(zr, zip.NewWriter(&output), NewContext(archive.ZipFormat).WithStabilizers(AllZipStabilizers))
			if err != nil {
				t.Fatalf("StabilizeZip(%v) = %v, want nil", tc.test, err)
			}
			var got []archive.ZipEntry
			{
				zr := must(zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len())))
				for _, ent := range zr.File {
					got = append(got, archive.ZipEntry{FileHeader: &ent.FileHeader, Body: must(io.ReadAll(must(ent.Open())))})
				}
			}
			if len(got) != len(tc.expected) {
				t.Fatalf("StabilizeZip(%v) = %v, want %v", tc.test, got, tc.expected)
			}
			for i := range got {
				if !all(
					got[i].FileHeader.Name == tc.expected[i].FileHeader.Name,
					bytes.Equal(got[i].Body, tc.expected[i].Body),
					got[i].FileHeader.Modified.Equal(tc.expected[i].FileHeader.Modified),
					got[i].FileHeader.Comment == tc.expected[i].FileHeader.Comment,
				) {
					t.Fatalf("StabilizeZip(%v) = %v, want %v", tc.test, got, tc.expected)
				}
			}
		})
	}
}

func TestStableZipFileMode(t *testing.T) {
	type result struct {
		CreatorOS uint16
		Attrs     uint32
		Mode      fs.FileMode
	}
	regular := result{CreatorOS: 3, Attrs: 0o100777 << 16, Mode: 0o777}
	dir := result{CreatorOS: 3, Attrs: 0o040777<<16 | 0x10, Mode: fs.ModeDir | 0o777}
	for _, tc := range []struct {
		name      string
		entry     string
		creatorOS uint16
		attrs     uint32
		want      result
	}{
		{name: "UnixRegular", entry: "f", creatorOS: 3, attrs: 0o100644 << 16, want: regular},
		{name: "UnixExecutable", entry: "f", creatorOS: 3, attrs: 0o100755 << 16, want: regular},
		{name: "MacOSRegular", entry: "f", creatorOS: 19, attrs: 0o100644 << 16, want: regular},
		{name: "FATZeroUpper", entry: "f", creatorOS: 0, attrs: 0x21, want: regular},
		{name: "FATWindowsPython", entry: "f", creatorOS: 0, attrs: 0o100666 << 16, want: regular},
		{name: "MissingFileType", entry: "f", creatorOS: 0, attrs: 0o644 << 16, want: regular},
		{name: "UnixDir", entry: "d/", creatorOS: 3, attrs: 0o040755<<16 | 0x10, want: dir},
		{name: "FATDir", entry: "d/", creatorOS: 0, attrs: 0x10, want: dir},
		{name: "Symlink", entry: "l", creatorOS: 3, attrs: 0o120755 << 16, want: result{CreatorOS: 3, Attrs: 0o120777 << 16, Mode: fs.ModeSymlink | 0o777}},
		{name: "FATSymlinkUpperBits", entry: "l", creatorOS: 0, attrs: 0o120777 << 16, want: result{CreatorOS: 3, Attrs: 0o120777 << 16, Mode: fs.ModeSymlink | 0o777}},
		{name: "NamedPipe", entry: "p", creatorOS: 3, attrs: 0o010644 << 16, want: result{CreatorOS: 3, Attrs: 0o010777 << 16, Mode: fs.ModeNamedPipe | 0o777}},
		{name: "Setuid", entry: "f", creatorOS: 3, attrs: 0o104755 << 16, want: result{CreatorOS: 3, Attrs: 0o104777 << 16, Mode: fs.ModeSetuid | 0o777}},
		{name: "Setgid", entry: "f", creatorOS: 3, attrs: 0o102644 << 16, want: result{CreatorOS: 3, Attrs: 0o102777 << 16, Mode: fs.ModeSetgid | 0o777}},
		{name: "Sticky", entry: "f", creatorOS: 3, attrs: 0o101755 << 16, want: result{CreatorOS: 3, Attrs: 0o101777 << 16, Mode: fs.ModeSticky | 0o777}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var in, out bytes.Buffer
			zw := zip.NewWriter(&in)
			must(zw.CreateHeader(&zip.FileHeader{Name: tc.entry, CreatorVersion: tc.creatorOS<<8 | 30, ExternalAttrs: tc.attrs}))
			orDie(zw.Close())
			zr := must(zip.NewReader(bytes.NewReader(in.Bytes()), int64(in.Len())))
			orDie(StabilizeZip(zr, zip.NewWriter(&out), NewContext(archive.ZipFormat).WithStabilizers([]Stabilizer{StableZipFileMode})))
			zrOut := must(zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len())))
			fh := zrOut.File[0].FileHeader
			got := result{CreatorOS: fh.CreatorVersion >> 8, Attrs: fh.ExternalAttrs, Mode: fh.Mode()}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("header mode mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

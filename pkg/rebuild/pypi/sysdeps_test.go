// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package pypi

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/oss-rebuild/pkg/archive"
	"github.com/google/oss-rebuild/pkg/archive/archivetest"
	"github.com/google/oss-rebuild/pkg/rebuild/pypi/platform"
)

func createTestELF(importedLibs []string, soname string) []byte {
	strtab := []byte{0}
	strOffsets := make(map[string]uint64)
	addStr := func(s string) uint64 {
		if s == "" {
			return 0
		}
		if off, ok := strOffsets[s]; ok {
			return off
		}
		off := uint64(len(strtab))
		strtab = append(strtab, []byte(s)...)
		strtab = append(strtab, 0)
		strOffsets[s] = off
		return off
	}
	for _, lib := range importedLibs {
		addStr(lib)
	}
	sonameOff := addStr(soname)
	type dynEntry struct {
		tag uint64
		val uint64
	}
	var dynEntries []dynEntry
	for _, lib := range importedLibs {
		dynEntries = append(dynEntries, dynEntry{tag: 1, val: strOffsets[lib]}) // DT_NEEDED
	}
	if soname != "" {
		dynEntries = append(dynEntries, dynEntry{tag: 14, val: sonameOff}) // DT_SONAME
	}
	dynEntries = append(dynEntries, dynEntry{tag: 5, val: 0})                    // DT_STRTAB
	dynEntries = append(dynEntries, dynEntry{tag: 10, val: uint64(len(strtab))}) // DT_STRSZ
	dynEntries = append(dynEntries, dynEntry{tag: 0, val: 0})                    // DT_NULL
	shstrtab := []byte("\x00.dynamic\x00.dynstr\x00.shstrtab\x00")
	dynDataOffset := uint64(64 + 4*64)
	dynDataSize := uint64(len(dynEntries) * 16)
	dynstrDataOffset := dynDataOffset + dynDataSize
	dynstrDataSize := uint64(len(strtab))
	shstrtabDataOffset := dynstrDataOffset + dynstrDataSize
	shstrtabDataSize := uint64(len(shstrtab))
	buf := new(bytes.Buffer)
	// ELF64 Header (64 bytes)
	hdr := make([]byte, 64)
	copy(hdr[0:4], []byte{0x7f, 'E', 'L', 'F'})
	hdr[4] = 2                                    // ELFCLASS64
	hdr[5] = 1                                    // ELFDATA2LSB
	hdr[6] = 1                                    // EV_CURRENT
	binary.LittleEndian.PutUint16(hdr[16:18], 3)  // ET_DYN
	binary.LittleEndian.PutUint16(hdr[18:20], 62) // EM_X86_64
	binary.LittleEndian.PutUint32(hdr[20:24], 1)  // e_version
	binary.LittleEndian.PutUint64(hdr[40:48], 64) // e_shoff
	binary.LittleEndian.PutUint16(hdr[52:54], 64) // e_ehsize
	binary.LittleEndian.PutUint16(hdr[58:60], 64) // e_shentsize
	binary.LittleEndian.PutUint16(hdr[60:62], 4)  // e_shnum
	binary.LittleEndian.PutUint16(hdr[62:64], 3)  // e_shstrndx
	buf.Write(hdr)
	// Section 0: SHT_NULL (64 bytes)
	buf.Write(make([]byte, 64))
	// Section 1: .dynamic (64 bytes)
	shDyn := make([]byte, 64)
	binary.LittleEndian.PutUint32(shDyn[0:4], 1)               // sh_name (".dynamic")
	binary.LittleEndian.PutUint32(shDyn[4:8], 6)               // sh_type (SHT_DYNAMIC)
	binary.LittleEndian.PutUint64(shDyn[8:16], 3)              // sh_flags (SHF_WRITE | SHF_ALLOC)
	binary.LittleEndian.PutUint64(shDyn[16:24], 0x1000)        // sh_addr
	binary.LittleEndian.PutUint64(shDyn[24:32], dynDataOffset) // sh_offset
	binary.LittleEndian.PutUint64(shDyn[32:40], dynDataSize)   // sh_size
	binary.LittleEndian.PutUint32(shDyn[40:44], 2)             // sh_link (section 2 is .dynstr)
	binary.LittleEndian.PutUint64(shDyn[48:56], 8)             // sh_addralign
	binary.LittleEndian.PutUint64(shDyn[56:64], 16)            // sh_entsize
	buf.Write(shDyn)
	// Section 2: .dynstr (64 bytes)
	shDynStr := make([]byte, 64)
	binary.LittleEndian.PutUint32(shDynStr[0:4], 10)                 // sh_name (".dynstr")
	binary.LittleEndian.PutUint32(shDynStr[4:8], 3)                  // sh_type (SHT_STRTAB)
	binary.LittleEndian.PutUint64(shDynStr[8:16], 2)                 // sh_flags (SHF_ALLOC)
	binary.LittleEndian.PutUint64(shDynStr[16:24], 0x2000)           // sh_addr
	binary.LittleEndian.PutUint64(shDynStr[24:32], dynstrDataOffset) // sh_offset
	binary.LittleEndian.PutUint64(shDynStr[32:40], dynstrDataSize)   // sh_size
	binary.LittleEndian.PutUint64(shDynStr[48:56], 1)                // sh_addralign
	buf.Write(shDynStr)
	// Section 3: .shstrtab (64 bytes)
	shShStrTab := make([]byte, 64)
	binary.LittleEndian.PutUint32(shShStrTab[0:4], 18)                   // sh_name (".shstrtab")
	binary.LittleEndian.PutUint32(shShStrTab[4:8], 3)                    // sh_type (SHT_STRTAB)
	binary.LittleEndian.PutUint64(shShStrTab[24:32], shstrtabDataOffset) // sh_offset
	binary.LittleEndian.PutUint64(shShStrTab[32:40], shstrtabDataSize)   // sh_size
	binary.LittleEndian.PutUint64(shShStrTab[48:56], 1)                  // sh_addralign
	buf.Write(shShStrTab)
	for _, d := range dynEntries {
		binary.Write(buf, binary.LittleEndian, d.tag)
		binary.Write(buf, binary.LittleEndian, d.val)
	}
	buf.Write(strtab)
	buf.Write(shstrtab)
	return buf.Bytes()
}

func TestUnbundledSoname(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "DashedStemWithVersionAfterHash",
			input: "libpango-1-e80d1584.0.so.0.4200.3",
			want:  "libpango-1.0.so.0",
		},
		{
			name:  "DashedStemBeforeHash",
			input: "libpixman-1-06469c37.so.0.38.4",
			want:  "libpixman-1.so.0",
		},
		{
			name:  "DoubleAuditwheelHashThreePartVersion",
			input: "libgfortran-83c28eba-468e71e5.so.5.0.0",
			want:  "libgfortran.so.5",
		},
		{
			name:  "DoubleAuditwheelHashSingleVersion",
			input: "libgcc_s-0cd532bd-c8f934f9.so.1",
			want:  "libgcc_s.so.1",
		},
		{
			name:  "ShortHexSuffixPreserved",
			input: "libfoo-deadbeef-cafe.so",
			want:  "libfoo-deadbeef-cafe.so",
		},
		{
			name:  "TwoPartVersionPreserved",
			input: "libjbig-2504a0c3.so.2.1",
			want:  "libjbig.so.2.1",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := unbundledSoname(tc.input); got != tc.want {
				t.Errorf("unbundledSoname(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestInferELFSystemDeps(t *testing.T) {
	extELF := createTestELF([]string{
		"libc.so",
		"libc.so.6",
		"libgfortran-12345678.so.5.0.0",
		"libgfortran-83c28eba-468e71e5.so.5.0.0",
		"libcgraph-17278668.so.6.0.0",
		"libcdt.so.5",
		"libssl-abcdef12.so.1.1",
		"libpython3.10.so.1.0",
		"_helper.cpython-310-x86_64-linux-gnu.so",
		"libfoo.abi3.so",
		"libc10.so",
	}, "")
	bundledELF := createTestELF([]string{"libc.so.6", "libexpat.so.1"}, "libgvc.so.6")
	internalWheelELF := createTestELF([]string{"libstdc++.so.6"}, "libc10.so")
	entries := []archive.ZipEntry{
		{
			FileHeader: &zip.FileHeader{Name: "pygraphviz/_graphviz.cpython-310-x86_64-linux-gnu.so"},
			Body:       extELF,
		},
		{
			FileHeader: &zip.FileHeader{Name: "pygraphviz.libs/libgvc-12345678.so.6.2"},
			Body:       bundledELF,
		},
		{
			FileHeader: &zip.FileHeader{Name: "pygraphviz.libs/libpathplan-abcdef01.so.4.0.0"},
			Body:       createTestELF(nil, ""),
		},
		{
			FileHeader: &zip.FileHeader{Name: ".libs_cffi_backend/libffi-12345678.so.8.1.0"},
			Body:       createTestELF(nil, ""),
		},
		{
			FileHeader: &zip.FileHeader{Name: "numpy.libs/libgfortran-83c28eba-468e71e5.so.5.0.0"},
			Body:       createTestELF(nil, "libgfortran-83c28eba-468e71e5.so.5.0.0"),
		},
		{
			FileHeader: &zip.FileHeader{Name: "pygraphviz.libs/libignored.so.debug"},
			Body:       []byte("debug info"),
		},
		{
			FileHeader: &zip.FileHeader{Name: "pygraphviz/lib/libc10.so"},
			Body:       internalWheelELF,
		},
		{
			FileHeader: &zip.FileHeader{Name: "pygraphviz/graph.py"},
			Body:       []byte("print('hello')"),
		},
		{
			FileHeader: &zip.FileHeader{Name: "pygraphviz/corrupt.so"},
			Body:       []byte("not an elf binary"),
		},
	}
	buf := must(archivetest.ZipFile(entries))
	zr := must(zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len())))
	tests := []struct {
		name string
		libc platform.LibcImpl
		want []string
	}{
		{
			name: "GlibcManylinux",
			libc: platform.Glibc,
			want: []string{
				"libcgraph.so.6()(64bit)",
				"/usr/lib64/libcgraph.so",
				"libcdt.so.5()(64bit)",
				"/usr/lib64/libcdt.so",
				"libssl.so.1.1()(64bit)",
				"/usr/lib64/libssl.so",
				"libgvc.so.6()(64bit)",
				"/usr/lib64/libgvc.so",
				"libexpat.so.1()(64bit)",
				"/usr/lib64/libexpat.so",
				"libpathplan.so.4()(64bit)",
				"/usr/lib64/libpathplan.so",
				"libffi.so.8()(64bit)",
				"/usr/lib64/libffi.so",
			},
		},
		{
			name: "MuslMusllinux",
			libc: platform.Musl,
			want: []string{
				"so:libcgraph.so.6",
				"pc:libcgraph",
				"so:libcdt.so.5",
				"pc:libcdt",
				"so:libssl.so.1.1",
				"pc:libssl",
				"so:libgvc.so.6",
				"pc:libgvc",
				"so:libexpat.so.1",
				"pc:libexpat",
				"so:libpathplan.so.4",
				"pc:libpathplan",
				"so:libffi.so.8",
				"pc:libffi",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := inferELFSystemDeps(zr, tc.libc)
			if err != nil {
				t.Fatalf("inferELFSystemDeps() unexpected error: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("inferELFSystemDeps() diff (-want +got):\n%s", diff)
			}
		})
	}
}

func TestInferELFSystemDepsWheelBornBundledLibs(t *testing.T) {
	tests := []struct {
		name    string
		entries []archive.ZipEntry
		libc    platform.LibcImpl
		want    []string
	}{
		{
			name: "NumpyManylinuxWheelBornOpenBLAS",
			entries: []archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "numpy/_core/_multiarray_umath.cpython-312-x86_64-linux-gnu.so"},
					Body:       createTestELF([]string{"libscipy_openblas64_-61654e39.so", "libm.so.6", "libc.so.6"}, ""),
				},
				{
					FileHeader: &zip.FileHeader{Name: "numpy.libs/libscipy_openblas64_-61654e39.so"},
					Body:       createTestELF([]string{"libgfortran-83c28eba-468e71e5.so.5.0.0", "libm.so.6", "libc.so.6"}, "libscipy_openblas64_-61654e39.so"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "numpy.libs/libgfortran-83c28eba-468e71e5.so.5.0.0"},
					Body:       createTestELF([]string{"libquadmath-2284e583-a9307bba.so.0.0.0", "libz.so.1", "libc.so.6"}, "libgfortran-83c28eba-468e71e5.so.5.0.0"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "numpy.libs/libquadmath-2284e583-a9307bba.so.0.0.0"},
					Body:       createTestELF([]string{"libc.so.6"}, "libquadmath-2284e583-a9307bba.so.0.0.0"),
				},
			},
			libc: platform.Glibc,
			want: nil,
		},
		{
			name: "NumpyMusllinuxWheelBornOpenBLAS",
			entries: []archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "numpy/_core/_multiarray_umath.cpython-312-x86_64-linux-musl.so"},
					Body:       createTestELF([]string{"libscipy_openblas64_-9e5b0af3.so", "libgcc_s-0cd532bd.so.1", "libstdc++-5d72f927.so.6.0.33"}, ""),
				},
				{
					FileHeader: &zip.FileHeader{Name: "numpy.libs/libscipy_openblas64_-9e5b0af3.so"},
					Body:       createTestELF([]string{"libgfortran-2c33b284-17a27ac2.so.5.0.0"}, "libscipy_openblas64_-9e5b0af3.so"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "numpy.libs/libgfortran-2c33b284-17a27ac2.so.5.0.0"},
					Body:       createTestELF([]string{"libquadmath-bb76a5fc-feb0f212.so.0.0.0", "libgcc_s-0cd532bd-c8f934f9.so.1"}, "libgfortran-2c33b284-17a27ac2.so.5.0.0"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "numpy.libs/libquadmath-bb76a5fc-feb0f212.so.0.0.0"},
					Body:       createTestELF(nil, "libquadmath-bb76a5fc-feb0f212.so.0.0.0"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "numpy.libs/libgcc_s-0cd532bd-c8f934f9.so.1"},
					Body:       createTestELF(nil, "libgcc_s-0cd532bd-c8f934f9.so.1"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "numpy.libs/libgcc_s-0cd532bd.so.1"},
					Body:       createTestELF(nil, "libgcc_s-0cd532bd.so.1"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "numpy.libs/libstdc++-5d72f927.so.6.0.33"},
					Body:       createTestELF(nil, "libstdc++-5d72f927.so.6.0.33"),
				},
			},
			libc: platform.Musl,
			want: nil,
		},
		{
			name: "BundledLibNeedingPreHashedSoname",
			entries: []archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "pkg/_ext.cpython-312-x86_64-linux-gnu.so"},
					Body:       createTestELF([]string{"libscipy_openblas64_-61654e39.so", "libz.so.1"}, ""),
				},
				{
					FileHeader: &zip.FileHeader{Name: "pkg.libs/libscipy_openblas64_-61654e39.so"},
					Body:       createTestELF([]string{"libgfortran-83c28eba.so.5.0.0"}, "libscipy_openblas64_-61654e39.so"),
				},
			},
			libc: platform.Glibc,
			want: []string{
				"libz.so.1()(64bit)",
				"/usr/lib64/libz.so",
			},
		},
		{
			name: "WheelBornAndHostGraftedSameLibrary",
			entries: []archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "pkg/_ext.cpython-312-x86_64-linux-gnu.so"},
					Body:       createTestELF([]string{"libscipy_openblas64_-61654e39.so", "libz-cccccccc.so.1"}, ""),
				},
				{
					FileHeader: &zip.FileHeader{Name: "pkg.libs/libscipy_openblas64_-61654e39.so"},
					Body:       createTestELF([]string{"libz-aaaaaaaa-bbbbbbbb.so.1.2.13"}, "libscipy_openblas64_-61654e39.so"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "pkg.libs/libz-aaaaaaaa-bbbbbbbb.so.1.2.13"},
					Body:       createTestELF([]string{"libc.so.6"}, "libz-aaaaaaaa-bbbbbbbb.so.1"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "pkg.libs/libz-cccccccc.so.1.2.13"},
					Body:       createTestELF([]string{"libc.so.6"}, "libz-cccccccc.so.1"),
				},
			},
			libc: platform.Glibc,
			want: []string{
				"libz.so.1()(64bit)",
				"/usr/lib64/libz.so",
			},
		},
		{
			name: "HostGraftedSingleHashChainPreserved",
			entries: []archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "pkg/_ext.cpython-312-x86_64-linux-gnu.so"},
					Body:       createTestELF([]string{"libgvc-12345678.so.6"}, ""),
				},
				{
					FileHeader: &zip.FileHeader{Name: "pkg.libs/libgvc-12345678.so.6.2.0"},
					Body:       createTestELF([]string{"libcgraph-17278668.so.6", "libexpat.so.1"}, "libgvc-12345678.so.6"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "pkg.libs/libcgraph-17278668.so.6.0.0"},
					Body:       createTestELF([]string{"libc.so.6"}, "libcgraph-17278668.so.6"),
				},
			},
			libc: platform.Glibc,
			want: []string{
				"libgvc.so.6()(64bit)",
				"/usr/lib64/libgvc.so",
				"libcgraph.so.6()(64bit)",
				"/usr/lib64/libcgraph.so",
				"libexpat.so.1()(64bit)",
				"/usr/lib64/libexpat.so",
			},
		},
		{
			name: "MultiHopWheelBornChain",
			entries: []archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "pkg/_ext.cpython-312-x86_64-linux-gnu.so"},
					Body:       createTestELF([]string{"libopenblas-11111111.so.0"}, ""),
				},
				{
					FileHeader: &zip.FileHeader{Name: "pkg.libs/libopenblas-11111111.so.0.3"},
					Body:       createTestELF([]string{"liblapack-22222222.so.3"}, "libopenblas-11111111.so.0"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "pkg.libs/liblapack-22222222.so.3.11"},
					Body:       createTestELF([]string{"libgfortran-83c28eba-468e71e5.so.5.0.0"}, "liblapack-22222222.so.3"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "pkg.libs/libgfortran-83c28eba-468e71e5.so.5.0.0"},
					Body:       createTestELF([]string{"libc.so.6"}, "libgfortran-83c28eba-468e71e5.so.5.0.0"),
				},
			},
			libc: platform.Glibc,
			want: nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			buf := must(archivetest.ZipFile(tc.entries))
			zr := must(zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len())))
			got, err := inferELFSystemDeps(zr, tc.libc)
			if err != nil {
				t.Fatalf("inferELFSystemDeps() unexpected error: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("inferELFSystemDeps() diff (-want +got):\n%s", diff)
			}
		})
	}
}

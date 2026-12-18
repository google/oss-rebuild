// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

// Wheel ELF system dependency extraction infers the C, C++, and Fortran shared
// library packages required to rebuild a Linux platform wheel from source.
//
// Python binary wheels (`manylinux` and `musllinux`) do not declare external
// system libraries in `.dist-info` metadata. Instead, compiled Python extension
// modules and bundled shared libraries inside the wheel archive retain ELF
// `.dynamic` sections (`SHT_DYNAMIC`) and dynamic string tables (`.dynstr`)
// that record the shared object name (SONAME) a library provides (`DT_SONAME`)
// and the shared libraries it links against (`DT_NEEDED`).
//
// When the PyPA `auditwheel repair` tool builds a distributable wheel, it
// checks every ELF binary's `DT_NEEDED` imports against the target platform
// tag's PEP symbol policy:
//   - External libraries outside the policy: `auditwheel` copies the resolved
//     shared library file into `<pkg>.libs/` (or `.libs_<pkg>/` in older
//     `auditwheel` releases), inserts an 8-character hash before the first dot
//     in both the filename and the library's `DT_SONAME` (such as
//     `libcgraph-17278668.so.6.0.0`) to prevent dynamic linker collisions, and
//     rewrites the importing binary's `DT_NEEDED` entry via `patchelf`.
//   - Policy-allowlisted libraries: Libraries that the platform policy assumes
//     the host system provides (such as `libc.so.6`, `libm.so.6`, `libGL.so.1`,
//     and `libX11.so.6`) are not copied into `.libs/` and keep their original
//     `DT_NEEDED` entries.
//   - Wheel-internal libraries: Shared libraries installed inside the package's
//     own module tree outside `.libs/` (such as `torch/lib/libc10.so`) are
//     built by the project itself rather than provided by system packages.
//
// `inferELFSystemDeps` recovers the upstream system package specifiers in four
// steps:
//  1. Candidate collection (`isBundledLibPath`): Scans `.so` and `.so.<ver>`
//     ELF entries (up to `maxELFFileSize`) in the wheel zip archive. Each ELF
//     file's own name is taken from `DT_SONAME` when present, falling back to
//     its archive filename. For bundled files in `<pkg>.libs/` or
//     `.libs_<pkg>/`, that name and its `DT_NEEDED` imports are added as
//     candidates unless the member is wheel-born (re-bundled from another
//     already-repaired wheel, in which case its hashed names are excluded
//     and its imports are skipped). For shared objects outside `.libs/`, both
//     the archive filename and `DT_SONAME` are recorded in `internalLibs` so
//     intra-wheel links are ignored, while their `DT_NEEDED` imports are
//     collected as candidates.
//  2. Unbundling and SONAME normalization (`unbundledSoname`): Strips one or
//     more `auditwheel` `-<8+ hex>` hash suffixes (`auditwheelHashPat`) and
//     collapses 3-component `major.minor.patch` symlink target versions back to
//     the major application binary interface (ABI) version (`sonameFullVersionPat`,
//     turning `libcgraph-17278668.so.6.0.0` into `libcgraph.so.6`).
//     Two-component versions such as `libssl.so.1.1` are kept intact because
//     the minor number is part of the ABI SONAME.
//  3. Filtering (`isBuiltinLibrary`, `libraryStem`): Drops `internalLibs`,
//     Python extension modules (`.cpython-*`, `.pypy*`, `.abi3.so`), names
//     without a `lib<stem>.so` prefix, and core C, C++, Fortran, GCC, and
//     `libpython` runtime libraries pre-installed in PyPA build containers
//     (`builtinLibraries` and `builtinLibPrefixes`). Non-core PEP 513 and
//     PEP 599 allowlisted libraries such as `libGL.so.1` and `libX11.so.6` are
//     retained so their development headers are installed when an extension
//     links against them.
//  4. Package manager formatting (`formatLibraryDeps`): Rebuilding from source
//     requires both the runtime shared library and the development package that
//     provides headers and the unversioned linker symlink (`lib<stem>.so` for
//     `-l<stem>`):
//       - Glibc (`manylinux` / RPM `yum`): `<soname>()(64bit)` selects the
//         runtime package via the virtual capability that `rpmbuild` generates
//         from `DT_SONAME`. `/usr/lib64/lib<stem>.so` selects the `-devel`
//         package via RPM file-path resolution on the unversioned linker
//         symlink.
//       - Musl (`musllinux` / Alpine `apk`): `so:<soname>` selects the runtime
//         package via `apk`'s virtual shared-object index, and `pc:lib<stem>`
//         selects the `-dev` package via `apk`'s `pkg-config` virtual provider
//         index because `apk` does not index arbitrary file paths.
//
// References:
//   - System V ABI, Ch. 5 (Dynamic Linking: `.dynamic`, `DT_NEEDED`, `DT_SONAME`):
//     https://refspecs.linuxfoundation.org/elf/gabi4+/ch5.dynamic.html
//   - PyPA `auditwheel` (`repair`, `.libs` grafting, and `patchelf` hashing):
//     https://github.com/pypa/auditwheel
//   - PEP 513 (`manylinux1`), PEP 599 (`manylinux2014`), PEP 600 (perennial
//     `manylinux`), and PEP 656 (`musllinux`):
//     https://peps.python.org/pep-0513/
//     https://peps.python.org/pep-0599/
//     https://peps.python.org/pep-0600/
//     https://peps.python.org/pep-0656/
//   - Fedora Packaging Guidelines (Devel Packages and unversioned `.so` symlinks):
//     https://docs.fedoraproject.org/en-US/packaging-guidelines/#_devel_packages
//   - Alpine Linux `APKBUILD` Reference (`so:` and `pc:` virtual providers):
//     https://wiki.alpinelinux.org/wiki/APKBUILD_Reference

package pypi

import (
	"archive/zip"
	"bytes"
	"debug/elf"
	"fmt"
	"io"
	"path"
	re "regexp"
	"slices"
	"strings"

	"github.com/google/oss-rebuild/pkg/rebuild/pypi/platform"
	"github.com/pkg/errors"
)

const maxELFFileSize = 128 << 20 // 128 MiB

var (
	// sharedLibNamePat matches shared object filenames (.so or .so.<numeric-version>).
	sharedLibNamePat = re.MustCompile(`\.so(?:\.\d+)*$`)
	// auditwheel inserts an 8+ character hex hash right before the first dot in
	// the grafted shared library filename (e.g. libcgraph-17278668.so.6.0.0 -> libcgraph.so.6.0.0).
	// Libraries re-bundled from another repaired wheel carry multiple hash suffixes
	// (e.g. libgfortran-83c28eba-468e71e5.so.5.0.0 -> libgfortran.so.5.0.0).
	auditwheelHashPat = re.MustCompile(`^([^.]+?)(?:-[0-9a-fA-F]{8,})+\.`)
	// auditwheel names grafted files after the resolved symlink target, whereas
	// package managers index the SONAME, which carries only the major version (e.g. libcgraph.so.6.0.0 -> libcgraph.so.6).
	sonameFullVersionPat = re.MustCompile(`^(.+\.so\.\d+)\.\d+\.\d+$`)
	// Core C/C++/Fortran and GCC runtime libraries pre-installed in PyPA manylinux
	// and musllinux build containers that should not be installed as external packages.
	// NOTE: This intentionally omits non-core PEP 513/599 allowlisted libraries
	// such as libGL and libX11 so their development headers are still installed
	// when an extension links against them.
	builtinLibraries = []string{
		"ld64.so.1",
		"ld64.so.2",
		"linux-vdso.so.1",
		"libc.so", // musl
		"libc.so.6",
		"libm.so.6",
		"libmvec.so.1",
		"libpthread.so.0",
		"libdl.so.2",
		"librt.so.1",
		"libutil.so.1",
		"libresolv.so.2",
		"libnsl.so.1",
		"libcrypt.so.1",
		"libcrypt.so.2",
		"libanl.so.1",
		"libBrokenLocale.so.1",
		"libcidn.so.1",
		"libmemusage.so",
		"libpcprofile.so",
		"libSegFault.so",
		"libthread_db.so.1",
		"libatomic.so.1",
		"libstdc++.so.6",
		"libgcc_s.so.1",
		"libgomp.so.1",
		"libquadmath.so.0",
		"libgfortran.so.3",
		"libgfortran.so.4",
		"libgfortran.so.5",
	}
	builtinLibPrefixes = []string{"ld-linux", "ld-musl-", "libc.musl-", "libnss_", "libpython"}
)

func isBuiltinLibrary(soname string) bool {
	return slices.Contains(builtinLibraries, soname) ||
		slices.ContainsFunc(builtinLibPrefixes, func(p string) bool { return strings.HasPrefix(soname, p) })
}

// libraryStem extracts the C library stem from a SONAME (e.g. "libcgraph.so.6" -> "cgraph").
func libraryStem(soname string) string {
	if !strings.HasPrefix(soname, "lib") || strings.Contains(soname, ".cpython-") || strings.Contains(soname, ".pypy") || strings.HasSuffix(soname, ".abi3.so") {
		return ""
	}
	if idx := strings.LastIndex(soname, ".so"); idx > 3 {
		return soname[3:idx]
	}
	return ""
}

func isBundledLibPath(p string) bool {
	base := path.Base(path.Dir(p))
	return strings.HasSuffix(base, ".libs") || strings.HasPrefix(base, ".libs_")
}

// unbundledSoname strips auditwheel hash suffixes and normalizes 3-part file
// versions back to the major SONAME.
func unbundledSoname(name string) string {
	unbundled := auditwheelHashPat.ReplaceAllString(name, "$1.")
	return sonameFullVersionPat.ReplaceAllString(unbundled, "$1")
}

// auditwheelHashCount returns the number of consecutive auditwheel hash
// suffixes before the first dot in name.
func auditwheelHashCount(name string) int {
	m := auditwheelHashPat.FindStringSubmatch(name)
	if m == nil {
		return 0
	}
	return strings.Count(m[0][len(m[1]):len(m[0])-1], "-")
}

// formatLibraryDeps formats a normalized SONAME into runtime and development
// package manager specifiers for the target libc family.
// NOTE: Glibc specifiers assume a 64-bit target architecture, matching
// platform.SelectBaseImage which currently supports x86_64. Musl development
// package specifiers use pc:lib<stem> because apk does not index arbitrary
// header or linker symlink file paths.
func formatLibraryDeps(soname string, libc platform.LibcImpl) []string {
	stem := libraryStem(soname)
	if stem == "" {
		return nil
	}
	switch libc {
	case platform.Musl:
		return []string{"so:" + soname, "pc:lib" + stem}
	case platform.Glibc:
		return []string{soname + "()(64bit)", "/usr/lib64/lib" + stem + ".so"}
	default:
		panic(fmt.Sprintf("unexpected libc implementation %q", libc))
	}
}

type parsedELFMember struct {
	baseName string
	soname   string   // DT_SONAME, or baseName when unset
	bundled  bool     // in <pkg>.libs/ or .libs_<pkg>/
	imported []string // DT_NEEDED entries
}

// wheelBornLibs tracks ".libs/" members that came from another pip-installed
// wheel (such as scipy-openblas64 re-bundled into numpy) rather than a host
// system package. Such libraries carry stacked auditwheel hashes (repaired once
// in the origin wheel and again here), import another wheel-born library, or
// import a single-hash name absent from this wheel's ".libs/" directory.
// Excluded members drop out together with their imports because the rebuild
// installs the origin wheel rather than compiling it.
type wheelBornLibs struct {
	excluded          map[string]bool // raw filenames and SONAMEs classified wheel-born
	singleHashBundled map[string]bool // raw single-hash names bundled in this wheel
}

func (w *wheelBornLibs) recordBundled(names ...string) {
	if slices.ContainsFunc(names, func(s string) bool { return auditwheelHashCount(s) >= 2 }) {
		w.exclude(names...)
		return
	}
	for _, s := range names {
		if auditwheelHashCount(s) == 1 && !w.excluded[s] {
			if w.singleHashBundled == nil {
				w.singleHashBundled = make(map[string]bool)
			}
			w.singleHashBundled[s] = true
		}
	}
}

func (w *wheelBornLibs) exclude(names ...string) bool {
	var added bool
	for _, s := range names {
		if !w.excluded[s] {
			if w.excluded == nil {
				w.excluded = make(map[string]bool)
			}
			w.excluded[s] = true
			delete(w.singleHashBundled, s)
			added = true
		}
	}
	return added
}

func (w *wheelBornLibs) matches(m parsedELFMember) bool {
	if w.excluded[m.baseName] || w.excluded[m.soname] {
		return true
	}
	for _, imp := range m.imported {
		n := auditwheelHashCount(imp)
		if w.excluded[imp] || n >= 2 || (n == 1 && !w.singleHashBundled[imp]) {
			return true
		}
	}
	return false
}

// inferELFSystemDeps extracts shared library dependencies from ELF shared
// objects in a wheel archive and formats them for the target libc's package
// manager.
func inferELFSystemDeps(zr *zip.Reader, libc platform.LibcImpl) ([]string, error) {
	var members []parsedELFMember
	internalLibs := make(map[string]bool)
	var wheelBorn wheelBornLibs
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		baseName := path.Base(f.Name)
		if !sharedLibNamePat.MatchString(strings.ToLower(baseName)) {
			continue
		}
		bundled := isBundledLibPath(f.Name)
		if bundled {
			wheelBorn.recordBundled(baseName)
		}
		if f.UncompressedSize64 > maxELFFileSize {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, errors.Wrapf(err, "opening %s in wheel", f.Name)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, errors.Wrapf(err, "reading %s in wheel", f.Name)
		}
		ef, err := elf.NewFile(bytes.NewReader(data))
		if err != nil {
			continue
		}
		soname := baseName
		if sonames, err := ef.DynString(elf.DT_SONAME); err == nil && len(sonames) > 0 && sonames[0] != "" {
			soname = sonames[0]
		}
		if bundled {
			wheelBorn.recordBundled(baseName, soname)
		} else {
			internalLibs[unbundledSoname(baseName)] = true
			internalLibs[unbundledSoname(soname)] = true
		}
		// NOTE: Ignore missing or unreadable dynamic sections so inference fails open.
		imported, _ := ef.ImportedLibraries()
		members = append(members, parsedELFMember{
			baseName: baseName,
			soname:   soname,
			bundled:  bundled,
			imported: imported,
		})
	}
	for changed := true; changed; {
		changed = false
		for _, m := range members {
			if m.bundled && wheelBorn.matches(m) && wheelBorn.exclude(m.baseName, m.soname) {
				changed = true
			}
		}
	}
	var rawCandidates []string
	for _, m := range members {
		if m.bundled {
			if wheelBorn.excluded[m.baseName] || wheelBorn.excluded[m.soname] {
				continue
			}
			rawCandidates = append(rawCandidates, m.soname)
		}
		rawCandidates = append(rawCandidates, m.imported...)
	}
	var deps []string
	for _, raw := range rawCandidates {
		// NOTE: Match exact hashed names rather than unbundled SONAMEs so a
		// host-grafted copy of the same library still emits system specifiers.
		if wheelBorn.excluded[raw] {
			continue
		}
		soname := unbundledSoname(raw)
		if soname == "" || internalLibs[soname] || isBuiltinLibrary(soname) {
			continue
		}
		deps = appendUnique(deps, formatLibraryDeps(soname, libc)...)
	}
	return deps, nil
}

func appendUnique(dst []string, src ...string) []string {
	for _, s := range src {
		if !slices.Contains(dst, s) {
			dst = append(dst, s)
		}
	}
	return dst
}

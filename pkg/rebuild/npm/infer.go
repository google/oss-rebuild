// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package npm

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/google/oss-rebuild/internal/gitx"
	"github.com/google/oss-rebuild/internal/glob"
	"github.com/google/oss-rebuild/internal/semver"
	"github.com/google/oss-rebuild/internal/uri"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	npmreg "github.com/google/oss-rebuild/pkg/registry/npm"
	"github.com/msuozzo/go-git2"
	"github.com/pkg/errors"
	"gopkg.in/yaml.v3"
)

func getPackageJSON(tree *git2.Tree, path string) (pkgJSON npmreg.PackageJSON, err error) {
	f, err := tree.File(path)
	if err != nil {
		return pkgJSON, err
	}
	p, err := f.Contents()
	if err != nil {
		return pkgJSON, err
	}
	return pkgJSON, json.Unmarshal([]byte(p), &pkgJSON)
}

// containsWorkspace reports whether rel matches the workspace glob patterns,
// applying "!" exclusions in order. Patterns rejected by glob.Match (such as
// multiple "**") are ignored.
func containsWorkspace(patterns []string, rel string) bool {
	matched := false
	for _, p := range patterns {
		p, neg := strings.CutPrefix(p, "!")
		p = strings.TrimPrefix(path.Clean(p), "/")
		if ok, err := glob.Match(p, rel); err == nil && ok {
			matched = !neg
		}
	}
	return matched
}

// findOwningWorkspace returns the nearest ancestor directory of pkgDir whose
// workspace patterns from packagesAt include pkgDir ("." for the repo root),
// or "".
func findOwningWorkspace(tree *git2.Tree, pkgDir string, packagesAt func(*git2.Tree, string) []string) string {
	pkgDir = path.Clean(pkgDir)
	if !fs.ValidPath(pkgDir) {
		return ""
	}
	for d := pkgDir; d != "."; {
		d = path.Dir(d)
		rel := strings.TrimPrefix(pkgDir, d+"/")
		if containsWorkspace(packagesAt(tree, d), rel) {
			return d
		}
	}
	return ""
}

func npmWorkspacePackages(tree *git2.Tree, dir string) []string {
	m, err := getPackageJSON(tree, path.Join(dir, "package.json"))
	if err != nil {
		return nil
	}
	return m.Workspaces
}

// findWorkspaceRoot returns the nearest ancestor directory of pkgDir whose
// package.json workspaces include pkgDir ("." for the repo root), or "".
func findWorkspaceRoot(tree *git2.Tree, pkgDir string) string {
	return findOwningWorkspace(tree, pkgDir, npmWorkspacePackages)
}

// pnpmWorkspacePackages returns the packages list from pnpm-workspace.yaml in
// dir, or nil when absent or containing only standalone settings.
// Reference: https://github.com/pnpm/pnpm/blob/release/10/workspace/read-manifest/src/index.ts
func pnpmWorkspacePackages(tree *git2.Tree, dir string) []string {
	f, err := tree.File(path.Join(dir, "pnpm-workspace.yaml"))
	if err != nil {
		return nil
	}
	raw, err := f.Contents()
	if err != nil {
		return nil
	}
	var ws struct {
		Packages []string `yaml:"packages"`
	}
	if yaml.Unmarshal([]byte(raw), &ws) != nil {
		return nil
	}
	return ws.Packages
}

func pinnedPNPMVersion(tree *git2.Tree, dir string) string {
	if _, err := tree.File(path.Join(dir, "pnpm-lock.yaml")); err != nil {
		return ""
	}
	m, err := getPackageJSON(tree, path.Join(dir, "package.json"))
	if err != nil {
		return ""
	}
	return parsePNPMVersion(m.PackageManager)
}

// findPNPMProject returns the workspace root ("" when standalone, "." for the
// repo root) and pinned pnpm version when pkgDir is a standalone pinned pnpm
// package or belongs to an ancestor pinned pnpm workspace.
func findPNPMProject(tree *git2.Tree, pkgDir string) (wsRoot, version string) {
	pkgDir = path.Clean(pkgDir)
	if !fs.ValidPath(pkgDir) {
		return "", ""
	}
	if v := pinnedPNPMVersion(tree, pkgDir); v != "" {
		return "", v
	}
	if d := findOwningWorkspace(tree, pkgDir, pnpmWorkspacePackages); d != "" {
		if v := pinnedPNPMVersion(tree, d); v != "" {
			return d, v
		}
	}
	return "", ""
}

// pnpmStrippedScripts are the lifecycle scripts pnpm's createExportableManifest
// removes from package.json when packing.
// Reference: https://github.com/pnpm/pnpm/blob/release/10/pkg-manifest/exportable-manifest/src/index.ts
var pnpmStrippedScripts = []string{"prepublishOnly", "prepack", "prepare", "postpack", "publish", "postpublish"}

// parsePNPMVersion extracts an exact pnpm version from a packageManager field
// such as "pnpm@10.23.0+sha512.abc".
func parsePNPMVersion(pm npmreg.PackageManager) string {
	name, ver, ok := strings.Cut(strings.TrimSpace(string(pm)), "@")
	if !ok || name != "pnpm" {
		return ""
	}
	ver, _, _ = strings.Cut(ver, "+")
	sv, err := semver.New(ver)
	if err != nil {
		return ""
	}
	return sv.String()
}

// pickPNPMPackTool returns "pnpm" when the published manifest matches pnpm
// pack, or "" to pack with npm. Pack-only packages without a strip signal
// return "" so they stay on NPMPackBuild and skip installing Node and deps.
func pickPNPMPackTool(pkgJSON npmreg.PackageJSON, vmeta *npmreg.NPMVersion, needsBuild bool) string {
	srcPM, pubPM := pkgJSON.PackageManager != "", vmeta.PackageManager != ""
	if srcPM && pubPM {
		return ""
	}
	stripped := srcPM
	for _, s := range pnpmStrippedScripts {
		_, inSrc := pkgJSON.Scripts[s]
		_, inPub := vmeta.Scripts[s]
		if inSrc && inPub {
			return ""
		}
		stripped = stripped || inSrc
	}
	if stripped || vmeta.NPMVersion == "" || needsBuild {
		return "pnpm"
	}
	return ""
}

// Published returns when t's version was uploaded to the registry.
func (Rebuilder) Published(ctx context.Context, t rebuild.Target, mux rebuild.RegistryMux) (time.Time, error) {
	pmeta, err := mux.NPM.Package(ctx, t.Package)
	if err != nil {
		return time.Time{}, errors.Wrap(err, "fetching package metadata")
	}
	ut, ok := pmeta.UploadTimes[t.Version]
	if !ok {
		return time.Time{}, errors.Errorf("no upload time for %s", t.Version)
	}
	return ut, nil
}

func (Rebuilder) InferRepo(ctx context.Context, t rebuild.Target, mux rebuild.RegistryMux) (string, error) {
	vmeta, err := mux.NPM.Version(ctx, t.Package, t.Version)
	if err != nil {
		return "", err
	}
	return uri.CanonicalizeRepoURI(vmeta.Repository.URL)
}

func (Rebuilder) CloneRepo(ctx context.Context, t rebuild.Target, repoURI string, ropt *gitx.RepositoryOptions) (r rebuild.RepoConfig, err error) {
	r.URI = repoURI
	repo, err := rebuild.LoadRepo(ctx, t.Package, ropt.Storer, ropt.Worktree, git.CloneOptions{URL: r.URI, RecurseSubmodules: git.NoRecurseSubmodules, NoCheckout: true})
	switch err {
	case nil:
		r.Repo = *repo
	case transport.ErrAuthenticationRequired:
		return r, errors.Errorf("repo invalid or private [repo=%s]", r.URI)
	default:
		return r, errors.Wrapf(err, "clone failed [repo=%s]", r.URI)
	}
	// Do package.json search.
	head, err := r.Repository.Head()
	if err != nil {
		return r, errors.Wrapf(err, "resolving HEAD [repo=%s]", r.URI)
	}
	c, err := r.Repository.CommitObject(head.Hash())
	if err != nil {
		return r, errors.Wrapf(err, "resolving HEAD commit [repo=%s]", r.URI)
	}
	_, pkgPath, err := findPackageJSON(r.Repository, c, t.Package)
	if err != nil {
		log.Printf("package.json path heuristic failed [pkg=%s,repo=%s]: %s\n", t.Package, r.URI, err.Error())
	}
	// InferStrategy runs the version search, bounded by the publish time.
	r.Dir = rebuild.DirOf(pkgPath)
	return r, nil
}

func pkgJSONRefMap(t rebuild.Target, rcfg *rebuild.RepoConfig, published time.Time) map[string]string {
	head, err := rcfg.Repository.Head()
	if err != nil {
		return nil
	}
	c, err := rcfg.Repository.CommitObject(head.Hash())
	if err != nil {
		return nil
	}
	_, pkgPath, err := findPackageJSON(rcfg.Repository, c, t.Package)
	if err != nil {
		return map[string]string{}
	}
	tm, err := pkgJSONSearch(t.Package, pkgPath, rcfg.Repository, published)
	if err != nil {
		log.Printf("package.json version heuristic failed [pkg=%s,repo=%s]: %s\n", t.Package, rcfg.URI, err.Error())
	}
	return tm
}

// PickNodeRelease selects the node release to build with: the one the
// publisher ran, which lerna records in its user agent, or else the newest
// release of an LTS line at the publish time.
func PickNodeRelease(meta *npmreg.NPMVersion, published time.Time) (npmreg.NodeRelease, error) {
	nodev := meta.NodeVersion
	if m := lernaNPMVersionRE.FindStringSubmatch(meta.NPMVersion); m != nil {
		nodev = m[1]
	}
	if nodev == "" {
		return nodeReleaseAt(published), nil
	}
	return nearestNodeRelease(nodev)
}

// nearestNodeRelease returns the release for version or else the next release
// above it. A version newer than the table gets the newest npm in the table.
func nearestNodeRelease(version string) (npmreg.NodeRelease, error) {
	nv, err := semver.New(version)
	if err != nil {
		return npmreg.NodeRelease{}, errors.Errorf("invalid node version: %s", version)
	}
	if newest := npmreg.UnofficialNodeReleases[0]; nv.Compare(newest.Version) > 0 {
		// Trust the future
		return npmreg.NodeRelease{Version: nv, NPM: newest.NPM}, nil
	}
	var best npmreg.NodeRelease
	for _, r := range npmreg.UnofficialNodeReleases {
		if cmp := r.Version.Compare(nv); cmp == 0 {
			return r, nil
		} else if cmp < 0 {
			return best, nil
		}
		// Skip update if major.minor match but patch version is lower
		if !(best.Version.Major == r.Version.Major && best.Version.Minor == r.Version.Minor) {
			best = r
		}
	}
	return best, nil
}

// nodeReleaseAt returns the newest release of an LTS line (even major) out by
// t. The table starts in 2019, when node 10 was the LTS line, so its oldest
// node 10 release stands in for earlier times.
func nodeReleaseAt(t time.Time) npmreg.NodeRelease {
	var oldest npmreg.NodeRelease
	for _, r := range npmreg.UnofficialNodeReleases {
		if r.Version.Major%2 != 0 || r.Version.Major < 10 {
			continue
		}
		if !r.Date.After(t) {
			return r
		}
		oldest = r
	}
	return oldest
}

// lernaNPMVersionRE matches the user agent lerna records in place of the npm
// version: lerna/<lerna version>/node@<process.version>+<arch> (<platform>).
var lernaNPMVersionRE = regexp.MustCompile(`^lerna/[^/]+/node@(v?\d+\.\d+\.\d+)`)

// PickNPMVersion selects the npm version used to pack the artifact. A missing
// _npmVersion, or one that is not a version such as lerna's user agent, gets
// the npm bundled with the node release PickNodeRelease selects.
func PickNPMVersion(meta *npmreg.NPMVersion, published time.Time) (string, error) {
	s, err := semver.New(meta.NPMVersion)
	if err != nil {
		// TODO: Lerna packages need their own strategy that installs and builds
		// from the repo root and mirrors lerna's pack.
		r, err := PickNodeRelease(meta, published)
		if err != nil {
			return "", err
		}
		s = r.NPM
	}
	if s.Build != "" {
		return "", errors.Errorf("Unsupported NPM version '%s'", meta.NPMVersion)
	}
	// NOTE: npm prereleases are superseded by their release within days.
	s.Prerelease = ""
	if s.Major < 5 {
		// NOTE: Upgrade all previous versions to 5.0.4 to fix incompatibilities.
		return "5.0.4", nil
	} else if s.Major == 5 && (s.Minor == 4 || s.Minor == 5) {
		// NOTE: Some versions of NPM 5 had issues with Node 9 and higher.
		// Fix: https://github.com/npm/npm/commit/c851bb503a756b7cd48d12ef0e12f39e6f30c577
		// Release: https://github.com/npm/npm/releases/tag/v5.6.0
		return "5.6.0", nil
	} else if s.Major == 6 && s.Minor == 9 && s.Patch == 1 {
		// NOTE: npm 6.9.1 was unpublished from the registry.
		return "6.9.2", nil
	}
	return s.String(), nil
}

func InferLocation(t rebuild.Target, vmeta *npmreg.NPMVersion, rcfg *rebuild.RepoConfig) (loc rebuild.Location, versionOverride string, err error) {
	// Initialize location with repo URI from config
	loc = rebuild.Location{
		Repo: rcfg.URI,
	}
	// Determine dir for build
	if vmeta.Directory != "" {
		if rcfg.Dir != "" && rcfg.Dir != vmeta.Directory {
			log.Printf("package.json path disagreement [metadata=%s,heuristic=%s]\n", vmeta.Directory, rcfg.Dir)
		}
		loc.Dir = vmeta.Directory
	} else {
		loc.Dir = rcfg.Dir
	}
	// Determine git ref to rebuild
	registryRef := vmeta.GitHEAD
	pkgJSONGuess := rcfg.RefMap[t.Version]
	tagGuess, err := rebuild.FindTagMatch(t.Package, t.Version, rcfg.Repository)
	if err != nil {
		return loc, "", errors.Wrapf(err, "[INTERNAL] tag heuristic error")
	}
	var c *git2.Commit
	var badVersionRef string
	switch {
	case registryRef != "":
		c, err = rcfg.Repository.CommitObject(git2.NewHash(registryRef))
		if err == nil {
			if newPath, err := findAndValidatePackageJSON(rcfg.Repository, c, t.Package, t.Version, loc.Dir); err != nil {
				log.Printf("registry ref invalid: %v", err)
				if strings.HasPrefix(err.Error(), "mismatched version") {
					badVersionRef = registryRef
				}
			} else {
				log.Printf("using registry ref: %s", registryRef[:9])
				loc.Ref = registryRef
				loc.Dir = rebuild.DirOf(newPath)
				return loc, "", nil
			}
		} else if errors.Is(err, git2.ErrObjectNotFound) {
			log.Printf("registry ref not found in repo")
		} else {
			return loc, "", errors.Wrapf(err, "[INTERNAL] Failed ref resolve from registry [repo=%s,ref=%s]", rcfg.URI, registryRef)
		}
		fallthrough
	case tagGuess != "":
		c, err = rcfg.Repository.CommitObject(git2.NewHash(tagGuess))
		if err == nil {
			if newPath, err := findAndValidatePackageJSON(rcfg.Repository, c, t.Package, t.Version, loc.Dir); err != nil {
				log.Printf("registry heuristic tag invalid: %v", err)
				if strings.HasPrefix(err.Error(), "mismatched version") {
					badVersionRef = tagGuess
				}
			} else {
				log.Printf("using tag heuristic ref: %s", tagGuess[:9])
				loc.Ref = tagGuess
				loc.Dir = rebuild.DirOf(newPath)
				return loc, "", nil
			}
		} else if errors.Is(err, git2.ErrObjectNotFound) {
			log.Printf("tag heuristic ref not found in repo")
		} else {
			return loc, "", errors.Wrapf(err, "[INTERNAL] Failed ref resolve from tag [repo=%s,ref=%s]", rcfg.URI, tagGuess)
		}
		fallthrough
	case pkgJSONGuess != "":
		c, err = rcfg.Repository.CommitObject(git2.NewHash(pkgJSONGuess))
		if err == nil {
			if newPath, err := findAndValidatePackageJSON(rcfg.Repository, c, t.Package, t.Version, loc.Dir); err != nil {
				log.Printf("registry heuristic git log invalid: %v", err)
				// NOTE: Omit badVersionRef default since the existing heuristic should
				// never select a ref with the version mismatch.
			} else {
				log.Printf("using git log heuristic ref: %s", pkgJSONGuess[:9])
				loc.Ref = pkgJSONGuess
				loc.Dir = rebuild.DirOf(newPath)
				return loc, "", nil
			}
		} else if errors.Is(err, git2.ErrObjectNotFound) {
			log.Printf("git log heuristic ref not found in repo")
		} else {
			return loc, "", errors.Wrapf(err, "[INTERNAL] Failed ref resolve from git log [repo=%s,ref=%s]", rcfg.URI, pkgJSONGuess)
		}
		fallthrough
	default:
		if badVersionRef != "" {
			log.Printf("using version override recovery: %s", badVersionRef[:9])
			loc.Ref = badVersionRef
			versionOverride = t.Version
			return loc, versionOverride, nil
		} else if registryRef == "" && tagGuess == "" && pkgJSONGuess == "" {
			return loc, "", rebuild.ErrNoRef
		} else {
			return loc, "", rebuild.ErrNoValidRef
		}
	}
}

func (Rebuilder) InferStrategy(ctx context.Context, t rebuild.Target, mux rebuild.RegistryMux, rcfg *rebuild.RepoConfig, hint rebuild.Strategy) (rebuild.Strategy, error) {
	name, version := t.Package, t.Version
	vmeta, err := mux.NPM.Version(ctx, name, version)
	if err != nil {
		return nil, err
	}
	pmeta, err := mux.NPM.Package(ctx, name)
	if err != nil {
		return nil, errors.Wrap(err, "[INTERNAL] fetching package metadata")
	}
	ut, ok := pmeta.UploadTimes[version]
	if !ok {
		return nil, errors.Errorf("[INTERNAL] upload time not found")
	}
	var versionOverride string
	loc := rebuild.Location{Repo: rcfg.URI, Dir: rcfg.Dir}
	lh, ok := hint.(*rebuild.LocationHint)
	if hint != nil && !ok {
		return nil, errors.Errorf("unsupported hint type: %T", hint)
	}
	if lh != nil && lh.Ref != "" {
		loc.Ref = lh.Ref
		if lh.Dir != "" {
			loc.Dir = lh.Dir
		}
	} else {
		if rcfg.RefMap == nil {
			rcfg.RefMap = pkgJSONRefMap(t, rcfg, ut)
		}
		loc, versionOverride, err = InferLocation(t, vmeta, rcfg)
		if err != nil {
			return nil, rebuild.ErrorWithFallbackRef(err, rcfg.Repository, rebuild.Location{Repo: rcfg.URI, Dir: rcfg.Dir}, ut)
		}
	}
	if lh != nil {
		loc.Submodules = lh.Submodules
	}
	if c, err := rcfg.Repository.CommitObject(git2.NewHash(loc.Ref)); err == nil {
		if tree, err := c.Tree(); err == nil {
			loc.Submodules = rebuild.MergeSubmodules(loc.Submodules, rebuild.Submodules(tree, loc.Repo))
		}
	}
	s, err := inferBuild(rcfg, vmeta, loc, versionOverride, ut)
	if err != nil {
		return nil, &rebuild.InferenceError{Detail: rebuild.InferenceErrorDetail{Location: loc, Published: ut}, Err: err}
	}
	return s, nil
}

// inferBuild chooses the pack or custom build for a resolved location.
func inferBuild(rcfg *rebuild.RepoConfig, vmeta *npmreg.NPMVersion, loc rebuild.Location, versionOverride string, ut time.Time) (rebuild.Strategy, error) {
	npmv, err := PickNPMVersion(vmeta, ut)
	if err != nil {
		return nil, err
	}
	c, err := rcfg.Repository.CommitObject(git2.NewHash(loc.Ref))
	if err != nil {
		return nil, err
	}
	tree, err := c.Tree()
	if err != nil {
		return nil, errors.Wrap(err, "[INTERNAL] fetching commit tree")
	}
	// If the package.json contains a build script, run that script with its
	// required dependencies prior to `npm pack`.
	pkgJSON, err := getPackageJSON(tree, path.Join(loc.Dir, "package.json"))
	if err != nil {
		log.Println("error fetching package.json:", err.Error())
	} else {
		_, hasPrepare := pkgJSON.Scripts["prepare"]
		_, hasPrepack := pkgJSON.Scripts["prepack"]
		// TODO: Detect similarly named scripts
		_, hasBuild := pkgJSON.Scripts["build"]
		needsBuild := hasPrepack || hasPrepare || hasBuild
		pnpmRoot, pnpmv := findPNPMProject(tree, loc.Dir)
		var packTool string
		if pnpmv != "" {
			packTool = pickPNPMPackTool(pkgJSON, vmeta, needsBuild)
		}
		if needsBuild || packTool != "" {
			// TODO: Consider limiting this case to only packages with a 'dist/' dir.
			node, err := PickNodeRelease(vmeta, ut)
			if err != nil {
				return nil, errors.Wrap(err, "[INTERNAL] picking node version")
			}
			// TODO: detect and install yarn
			b := &NPMCustomBuild{
				NPMVersion:      npmv,
				NodeVersion:     node.Version.String(),
				VersionOverride: versionOverride,
				RegistryTime:    ut,
				Location:        loc,
			}
			if hasBuild {
				b.Command = "build"
			}
			if pnpmv != "" {
				b.WorkspaceRoot = pnpmRoot
				b.PNPMVersion = pnpmv
				b.PackTool = packTool
			} else {
				b.WorkspaceRoot = findWorkspaceRoot(tree, loc.Dir)
				if !(hasPrepare || hasPrepack) {
					b.PrepackRemoveDeps = true
				}
				if v, _ := semver.New(npmv); v.Major <= 6 { // NOTE: PickNPMVersion guarantees a valid semver
					b.KeepRoot = true
				}
			}
			return b, nil
		}
	}
	return &NPMPackBuild{
		NPMVersion:      npmv,
		VersionOverride: versionOverride,
		Location:        loc,
	}, nil
}

// findAndValidatePackageJSON ensures the package config has the expected name and version,
// or finds a new version if necessary.
func findAndValidatePackageJSON(repo *git2.Repository, c *git2.Commit, name, version, guess string) (string, error) {
	t, err := c.Tree()
	if err != nil {
		return "", errors.Wrap(err, "fetching commit tree")
	}
	path := path.Join(guess, "package.json")
	orig, err := getPackageJSON(t, path)
	pkgJSON := &orig
	if err != nil || pkgJSON.Name != name {
		pkgJSON, path, err = findPackageJSON(repo, c, name)
	}
	if errors.Is(err, git2.ErrFileNotFound) {
		return path, errors.Errorf("package.json file not found [path=%s]", guess)
	} else if _, ok := err.(*json.SyntaxError); ok {
		return path, errors.Wrapf(err, "failed to parse package.json")
	} else if err != nil {
		return path, errors.Wrapf(err, "unknown package.json error")
	} else if pkgJSON.Name != name {
		return path, errors.Errorf("mismatched name [expected=%s,actual=%s,path=%s]", name, pkgJSON.Name, guess)
	} else if pkgJSON.Version != version {
		return path, errors.Errorf("mismatched version [expected=%s,actual=%s]", version, pkgJSON.Version)
	}
	return path, nil
}

func findPackageJSON(repo *git2.Repository, c *git2.Commit, pkg string) (*npmreg.PackageJSON, string, error) {
	t, err := c.Tree()
	if err != nil {
		return nil, "", errors.Wrap(err, "fetching commit tree")
	}
	wellKnownPaths := []string{
		"package.json",
		path.Join("packages", pkg[strings.IndexRune(pkg, '/')+1:], "package.json"),
	}
	for _, path := range wellKnownPaths {
		pkgJSON, err := getPackageJSON(t, path)
		if err != nil {
			if errors.Is(err, git2.ErrFileNotFound) {
				continue
			}
			if _, ok := err.(*json.SyntaxError); ok {
				continue
			}
			return nil, "", err
		}
		if pkg == pkgJSON.Name {
			return &pkgJSON, path, nil
		}
	}
	grs, err := repo.Grep(&git2.GrepOptions{
		CommitHash: c.Hash,
		PathSpecs:  []*regexp.Regexp{regexp.MustCompile(".*/package.json$")},
		Patterns:   []*regexp.Regexp{regexp.MustCompile(fmt.Sprintf(`"name":\s*"%s"`, pkg))},
	})
	if err != nil {
		return nil, "", err
	}
	var names []string
	var pkgJSONs []npmreg.PackageJSON
	for _, gr := range grs {
		pkgJSON, err := getPackageJSON(t, gr.FileName)
		if err != nil {
			continue
		}
		if pkg == pkgJSON.Name {
			names = append(names, gr.FileName)
			pkgJSONs = append(pkgJSONs, pkgJSON)
		}
	}
	if len(names) > 0 {
		if len(names) > 1 {
			log.Printf("Multiple package.json file candidates [pkg=%s,ref=%s,matches=%v]\n", pkg, c.Hash.String(), names)
		}
		return &pkgJSONs[0], names[0], nil
	}
	return nil, "", errors.Errorf("package.json heuristic found no matches")
}

// pkgJSONSearch maps each version the package.json at pkgJSONPath declares to
// the commit that declared it, within published's search window.
func pkgJSONSearch(pkg, pkgJSONPath string, repo *git2.Repository, published time.Time) (tm map[string]string, err error) {
	tm = make(map[string]string)
	if pkgJSONPath == "" {
		return tm, nil // no path matches
	}
	since, until := rebuild.SearchWindow(published)
	commitIter, err := repo.Log(&git2.LogOptions{
		Order:    git2.LogOrderCommitterTime,
		FileName: &pkgJSONPath,
		All:      true,
		Since:    since,
		Until:    until,
	})
	if err != nil {
		return nil, errors.Wrapf(err, "searching for commits touching package.json")
	}
	duplicates := make(map[string]string)
	err = commitIter.ForEach(func(c *git2.Commit) error {
		t, err := c.Tree()
		if err != nil {
			return errors.Wrapf(err, "fetching tree")
		}
		pkgJSON, err := getPackageJSON(t, pkgJSONPath)
		if _, ok := err.(*json.SyntaxError); ok {
			return nil // unable to parse
		} else if errors.Is(err, git2.ErrFileNotFound) {
			return nil // file deleted at this commit
		} else if err != nil {
			return errors.Wrapf(err, "fetching package.json")
		}
		if pkgJSON.Name != pkg {
			// TODO: Handle the case where the package name has changed.
			log.Printf("Package name mismatch [expected=%s,actual=%s,path=%s,ref=%s]\n", pkg, pkgJSON.Name, pkgJSONPath, c.Hash.String())
			return nil
		}
		ver := pkgJSON.Version
		if ver == "" {
			return nil
		}
		// If any are the same, return nil. (merges would create duplicates.)
		var foundMatch bool
		err = c.Parents().ForEach(func(c *git2.Commit) error {
			t, err := c.Tree()
			if err != nil {
				return errors.Wrapf(err, "fetching tree")
			}
			pkgJSON, err := getPackageJSON(t, pkgJSONPath)
			if err != nil {
				// TODO: Detect and record file moves.
				return nil
			}
			if pkgJSON.Name == pkg && pkgJSON.Version == ver {
				foundMatch = true
			}
			return nil
		})
		if err != nil {
			return errors.Wrapf(err, "comparing against parent package.json")
		}
		if !foundMatch {
			if tm[ver] != "" {
				// NOTE: This ignores commits processed later sequentially. Empirically, this seems to pick the better commit.
				if duplicates[ver] != "" {
					duplicates[ver] = fmt.Sprintf("%s,%s", duplicates[ver], c.Hash.String())
				} else {
					duplicates[ver] = fmt.Sprintf("%s,%s", tm[ver], c.Hash.String())
				}
			} else {
				tm[ver] = c.Hash.String()
			}
		}
		return nil
	})
	if len(duplicates) > 0 {
		for ver, dupes := range duplicates {
			log.Printf("Multiple matches found [pkg=%s,ver=%s,refs=%v]\n", pkg, ver, dupes)
		}
	}
	return
}

// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package rebuild

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/pkg/errors"
)

// Submodule defines a Git submodule checked out within a Location, specifying
// the Git repository, a reference (like a commit hash), and the checkout
// directory relative to the parent repository root.
type Submodule struct {
	Repo string `json:"repo" yaml:"repo"`
	Ref  string `json:"ref" yaml:"ref"`
	Dir  string `json:"dir" yaml:"dir,omitempty"`
}

// Location defines the source code to be used for a rebuild, specifying the Git
// repository, a reference (like a commit hash or tag), and an optional
// subdirectory for executing the build and/or for expected output.
type Location struct {
	Repo       string      `json:"repo" yaml:"repo"`
	Ref        string      `json:"ref" yaml:"ref"`
	Dir        string      `json:"dir" yaml:"dir,omitempty"`
	Submodules []Submodule `json:"submodules,omitempty" yaml:"submodules,omitempty"`
}

// dirPattern admits only characters that reflect a "normal" dir.
// TODO: Quote dirs in build script templates and admit any quotable dir.
var dirPattern = regexp.MustCompile(`^[\w.@+][\w.@+/-]*$`)

// Validate rejects directories that could escape the checkout or alter the
// build script they're interpolated into. Dirs come from registry metadata and
// repo trees, both controlled by the package author.
func (l Location) Validate() error {
	if l.Dir != "" && (!fs.ValidPath(l.Dir) || !dirPattern.MatchString(l.Dir)) {
		return errors.Errorf("invalid dir: %q", l.Dir)
	}
	for _, s := range l.Submodules {
		// Submodule dirs are interpolated single-quoted and real ones contain
		// spaces and parentheses, so allow them while rejecting ".", leading "-"
		// (git clone parses flags after the repo argument), quotes, and controls.
		if s.Dir == "." || strings.HasPrefix(s.Dir, "-") || !fs.ValidPath(s.Dir) || strings.ContainsFunc(s.Dir, func(r rune) bool { return r == '\'' || unicode.IsControl(r) }) {
			return errors.Errorf("invalid submodule dir: %q", s.Dir)
		}
	}
	return nil
}

// DirOf returns the directory containing the repo-relative file path p for use
// as a Location.Dir, normalizing the repo root to the canonical "".
func DirOf(p string) string {
	if d := path.Dir(p); d != "." {
		return d
	}
	return ""
}

// RequiredEnv describes any required properties about the build environment
type RequiredEnv struct {
	BaseImage  string   `json:"base_image,omitempty" yaml:"base_image,omitempty"`
	SystemDeps []string `json:"system_deps" yaml:"system_deps,omitempty"`
	// Privileged is true if this build definition requires elevated privileges
	Privileged bool `json:"privileged,omitempty" yaml:"privileged,omitempty"`
}

// Instructions represents the source, dependencies, and build steps to execute a rebuild.
type Instructions struct {
	// The location these instructions should be executed from.
	Location Location
	Source   string
	Deps     string
	Build    string
	// Where the generated artifact can be found.
	OutputPath string
	Requires   RequiredEnv
}

// BuildEnv contains resources provided by the build environment that a strategy may use.
type BuildEnv struct {
	TimewarpHost string
	HasRepo      bool
}

// TimewarpURL constructs the correct URL for this ecosystem and registryTime.
func (b BuildEnv) TimewarpURL(ecosystem string, registryTime time.Time) (string, error) {
	if b.TimewarpHost == "" {
		return "", errors.New("TimewarpHost hasn't been configured for this BuildEnv")
	}
	return fmt.Sprintf("http://%s:%s@%s", ecosystem, registryTime.Format(time.RFC3339), b.TimewarpHost), nil
}

// TimewarpURLFromString constructs the correct URL for an ecosystem and a point in time.
// For most ecosystems, this moment is defined as an RFC 3339-formatted timestamp.
// For cargo, this is defined as a git commit hash representing a historical registry state.
func (b BuildEnv) TimewarpURLFromString(ecosystem string, registryMoment string) (string, error) {
	if ecosystem == "cargosparse" {
		if _, err := b.TimewarpURL(ecosystem, time.Now()); err != nil {
			return "", err
		}
		return fmt.Sprintf("sparse+http://%s:%s@%s/", ecosystem, registryMoment, b.TimewarpHost), nil
	} else if ecosystem == "cargogitarchive" {
		if _, err := b.TimewarpURL(ecosystem, time.Now()); err != nil {
			return "", err
		}
		return fmt.Sprintf("http://%s:%s@%s/", ecosystem, registryMoment, b.TimewarpHost), nil
	}
	registryTime, err := time.Parse(time.RFC3339, registryMoment)
	if err != nil {
		return "", errors.Wrap(err, "parsing time")
	}
	return b.TimewarpURL(ecosystem, registryTime)
}

// Strategy generates instructions to execute a rebuild.
type Strategy interface {
	GenerateFor(Target, BuildEnv) (Instructions, error)
}

// LocationHint is a partial strategy used to provide a hint (git repo, git ref) to the inference machinery, but it is not sufficient for execution.
type LocationHint struct {
	Location
}

// GenerateFor is unsupported for LocationHint.
func (s *LocationHint) GenerateFor(t Target, be BuildEnv) (Instructions, error) {
	return Instructions{}, errors.New("LocationHint must be expanded using inference")
}

// InferenceError is a strategy inference failure that came after the source
// location was resolved, so the source can still be checked out on its own.
type InferenceError struct {
	Detail InferenceErrorDetail
	Err    error
}

func (e *InferenceError) Error() string { return e.Err.Error() }
func (e *InferenceError) Unwrap() error { return e.Err }

// FailureKind is why inference fails for a target in a way a retry would repeat.
type FailureKind string

const (
	FailureNoRef    FailureKind = "NO_REF"   // no commit found for the version
	FailureOversize FailureKind = "OVERSIZE" // repository over the size limit
)

// InferenceErrorDetail is what a failed inference knew about its cause and the
// source it reached. It crosses the wire as an api.Detail, so its fields are
// the wire format.
type InferenceErrorDetail struct {
	Location  Location    `form:"location"`  // the source inference reached, if any
	Published time.Time   `form:"published"` // publish time of the version, for a timewarp registry pin
	Kind      FailureKind `form:"kind"`      // the named cause, if any
}

// Located reports whether inference reached a source.
func (d InferenceErrorDetail) Located() bool { return d.Location.Repo != "" }

// Reason implements api.Detail.
func (InferenceErrorDetail) Reason() string { return "BUILD_NOT_INFERRED" }

var _ Strategy = &LocationHint{}

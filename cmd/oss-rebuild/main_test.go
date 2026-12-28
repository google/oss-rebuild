// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
)

func TestGuessArtifact(t *testing.T) {
	tests := []struct {
		name   string
		target rebuild.Target
		want   string
	}{
		{
			name:   "NPMUnscoped",
			target: rebuild.Target{Ecosystem: rebuild.NPM, Package: "semver", Version: "5.7.2"},
			want:   "semver-5.7.2.tgz",
		},
		{
			name:   "NPMScoped",
			target: rebuild.Target{Ecosystem: rebuild.NPM, Package: "@eslint/json", Version: "2.1.1"},
			want:   "eslint-json-2.1.1.tgz",
		},
		{
			name:   "PyPIDashed",
			target: rebuild.Target{Ecosystem: rebuild.PyPI, Package: "absl-py", Version: "2.0.0"},
			want:   "absl_py-2.0.0-py3-none-any.whl",
		},
		{
			name:   "CratesIO",
			target: rebuild.Target{Ecosystem: rebuild.CratesIO, Package: "serde", Version: "1.0.0"},
			want:   "serde-1.0.0.crate",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := guessArtifact(tt.target)
			if err != nil {
				t.Fatalf("guessArtifact() error = %v", err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("guessArtifact() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

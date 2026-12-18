// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/google/oss-rebuild/internal/buildpolicy"
	"github.com/google/oss-rebuild/pkg/rebuild/npm"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/google/oss-rebuild/pkg/rebuild/schema"
	"google.golang.org/genai"
)

func TestCheckReviewsAllStrategies(t *testing.T) {
	target := rebuild.Target{Ecosystem: rebuild.NPM, Package: "pkg", Version: "1.0.0", Artifact: "pkg-1.0.0.tgz"}
	loc := rebuild.Location{Repo: "https://github.com/example/pkg", Ref: "0123456789abcdef0123456789abcdef01234567"}
	for _, tc := range []struct {
		name       string
		strategy   rebuild.Strategy
		verdict    string
		wantSource bool
		wantDeps   string
		wantBuild  string
		wantRefuse bool
		wantErr    string
	}{
		{
			name:       "TypedStrategyAllowed",
			strategy:   &npm.NPMPackBuild{Location: loc, NPMVersion: "10.0.0"},
			verdict:    buildpolicy.VerdictAllow,
			wantSource: true,
			wantDeps:   loc.Repo,
			wantBuild:  "npm",
		},
		{
			name:       "TypedStrategyRefused",
			strategy:   &npm.NPMPackBuild{Location: loc, NPMVersion: "10.0.0"},
			verdict:    buildpolicy.VerdictReject,
			wantSource: true,
			wantDeps:   loc.Repo,
			wantBuild:  "npm",
			wantRefuse: true,
		},
		{
			name:      "ManualStrategyRenderFallback",
			strategy:  &rebuild.ManualStrategy{Location: loc, Deps: "echo deps", Build: "echo build", OutputPath: "bad\npath"},
			verdict:   buildpolicy.VerdictAllow,
			wantDeps:  "echo deps",
			wantBuild: "echo build",
		},
		{
			name:     "UnrenderableStrategyErrors",
			strategy: &rebuild.LocationHint{Location: loc},
			wantErr:  "rendering strategy",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := NewDefaultAgent(target, &AgentDeps{})
			var seen []buildpolicy.ReviewInput
			a.reviewer = func(_ context.Context, in buildpolicy.ReviewInput) (*buildpolicy.Review, *genai.GenerateContentResponseUsageMetadata, error) {
				seen = append(seen, in)
				r := &buildpolicy.Review{Verdict: tc.verdict, Rationale: "checked"}
				if tc.verdict == buildpolicy.VerdictReject {
					r.Violations = []buildpolicy.Violation{{Rule: buildpolicy.RuleEdit, Line: "npm", Why: "disallowed"}}
				}
				return r, nil, nil
			}
			refusal, err := a.Check(context.Background(), &ProposeOpts{}, new(schema.NewStrategyOneOf(tc.strategy)))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				if len(seen) != 0 {
					t.Errorf("reviewer called %d times, want 0", len(seen))
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if (refusal != "") != tc.wantRefuse {
				t.Errorf("refusal = %q, wantRefuse = %v", refusal, tc.wantRefuse)
			}
			if len(seen) != 1 {
				t.Fatalf("reviewer called %d times, want 1", len(seen))
			}
			if seen[0].Target.Ref != loc.Ref {
				t.Errorf("ref = %q, want %q", seen[0].Target.Ref, loc.Ref)
			}
			if got := strings.Contains(seen[0].Deps, loc.Repo); got != tc.wantSource {
				t.Errorf("deps contains repo = %v, want %v (deps=%q)", got, tc.wantSource, seen[0].Deps)
			}
			if !strings.Contains(seen[0].Deps, tc.wantDeps) {
				t.Errorf("deps = %q, want substring %q", seen[0].Deps, tc.wantDeps)
			}
			if !strings.Contains(seen[0].Build, tc.wantBuild) {
				t.Errorf("build = %q, want substring %q", seen[0].Build, tc.wantBuild)
			}
		})
	}
}

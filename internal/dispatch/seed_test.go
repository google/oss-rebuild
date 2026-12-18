// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package dispatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/oss-rebuild/internal/db"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/google/oss-rebuild/pkg/rebuild/schema"
	"github.com/google/oss-rebuild/pkg/scheduler"
)

func sibling(id, version, stop string, updated time.Time) schema.AgentSession {
	return schema.AgentSession{
		ID: id, Status: schema.AgentSessionStatusCompleted, StopReason: stop, SuccessIteration: "it-" + id, Updated: updated,
		Target: rebuild.Target{Ecosystem: "npm", Package: "p", Version: version, Artifact: "p-" + version + ".tgz"},
	}
}

func TestNearestSibling(t *testing.T) {
	target := rebuild.Target{Ecosystem: "npm", Package: "p", Version: "1.4.0", Artifact: "p-1.4.0.tgz"}
	success := schema.AgentCompleteReasonSuccess
	for _, tc := range []struct {
		name     string
		sessions []schema.AgentSession
		want     string
	}{
		{name: "None", want: ""},
		{name: "NearestVersion", sessions: []schema.AgentSession{
			sibling("far", "1.0.0", success, testNow), sibling("near", "1.5.0", success, testNow), sibling("mid", "1.2.0", success, testNow),
		}, want: "near"},
		{name: "LatestOfEquallyNear", sessions: []schema.AgentSession{
			sibling("older", "1.3.0", success, testNow.Add(-time.Hour)), sibling("newer", "1.3.0", success, testNow),
		}, want: "newer"},
		{name: "Skipped", sessions: []schema.AgentSession{
			sibling("same-version", "1.4.0", success, testNow),
			sibling("failed", "1.3.0", schema.AgentCompleteReasonFailed, testNow),
			sibling("gave-up", "1.3.0", schema.AgentCompleteReasonGaveUp, testNow),
			editSession(sibling("running", "1.3.0", success, testNow), func(s *schema.AgentSession) { s.Status = schema.AgentSessionStatusRunning }),
			editSession(sibling("unconfirmed", "1.3.0", success, testNow), func(s *schema.AgentSession) { s.SuccessIteration = "" }),
			editSession(sibling("other-artifact", "1.3.0", success, testNow), func(s *schema.AgentSession) { s.Target.Artifact = "p-1.3.0.zip" }),
		}, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := nearestSibling(target, tc.sessions)
			var id string
			if got != nil {
				id = got.ID
			}
			if id != tc.want {
				t.Errorf("nearestSibling = %q, want %q", id, tc.want)
			}
		})
	}
}

func editSession(s schema.AgentSession, edit func(*schema.AgentSession)) schema.AgentSession {
	edit(&s)
	return s
}

func TestPassSeedsAgentLaunches(t *testing.T) {
	ctx := context.Background()
	strategy := &schema.StrategyOneOf{ManualStrategy: &rebuild.ManualStrategy{Build: "npm pack"}}
	f := &fakeAPI{}
	d := newTestDispatcher(Config{Batch: 10, MaxAgent: 5, AgentIterations: 5, MaxRetries: 3, InflightTimeout: time.Hour, Workers: 1}, f)
	d.Iterations = db.NewMemoryIterations()
	c := queued("p", scheduler.StageAgent)
	d.Campaigns.Upsert(ctx, c)
	s := sibling("sib", "0.9.0", schema.AgentCompleteReasonSuccess, testNow)
	s.Target.Package, s.Target.Artifact = c.Package, c.Package+"-0.9.0.tgz"
	d.Sessions.Insert(ctx, s)
	d.Iterations.Insert(ctx, schema.AgentIteration{
		ID:           s.SuccessIteration,
		SessionID:    s.ID,
		Status:       schema.AgentIterationStatusSuccess,
		Strategy:     strategy,
		PolicyResult: &schema.PolicyResult{Status: schema.PolicyStatusApproved},
	})
	// Add closer ineligible siblings to verify only approved iterations seed.
	approved := &schema.PolicyResult{Status: schema.PolicyStatusApproved}
	for _, skip := range []struct {
		id, version string
		it          *schema.AgentIteration
	}{
		{"held-sib", "0.9.9", &schema.AgentIteration{Status: schema.AgentIterationStatusSuccess, Strategy: strategy, PolicyResult: &schema.PolicyResult{Status: schema.PolicyStatusHeld}}},
		{"legacy-sib", "0.9.8", &schema.AgentIteration{Status: schema.AgentIterationStatusSuccess, Strategy: strategy}},
		{"failed-sib", "0.9.7", &schema.AgentIteration{Status: schema.AgentIterationStatusFailed, Strategy: strategy, PolicyResult: approved}},
		{"nostrat-sib", "0.9.6", &schema.AgentIteration{Status: schema.AgentIterationStatusSuccess, PolicyResult: approved}},
		{"missing-sib", "0.9.5", nil},
	} {
		sib := sibling(skip.id, skip.version, schema.AgentCompleteReasonSuccess, testNow)
		sib.Target.Package, sib.Target.Artifact = c.Package, c.Package+"-"+skip.version+".tgz"
		d.Sessions.Insert(ctx, sib)
		if skip.it != nil {
			skip.it.ID, skip.it.SessionID = sib.SuccessIteration, sib.ID
			d.Iterations.Insert(ctx, *skip.it)
		}
	}
	d.Pass(ctx, []scheduler.Campaign{c}, new(scheduler.Budget))
	if len(f.agents) != 1 {
		t.Fatalf("agent launches = %d, want 1", len(f.agents))
	}
	req := f.agents[0]
	if req.Context == nil || req.Context.Seed == nil {
		t.Fatalf("launch carries no seed")
	}
	if seed := req.Context.Seed; seed.Session != "sib" || seed.Version != "0.9.0" || seed.Strategy == nil {
		t.Errorf("seed = %+v", seed)
	}
	if req.MaxIterations != 6 {
		t.Errorf("max iterations = %d, want 6 with the seed's build", req.MaxIterations)
	}
}

type errIterations struct {
	db.Iterations
	failSession string
	err         error
}

func (e errIterations) Get(ctx context.Context, key db.IterationKey) (schema.AgentIteration, error) {
	if key.SessionID == e.failSession {
		return schema.AgentIteration{}, e.err
	}
	return e.Iterations.Get(ctx, key)
}

func TestSeedForIterationGetError(t *testing.T) {
	ctx := context.Background()
	wantErr := errors.New("boom")
	d := newTestDispatcher(Config{}, &fakeAPI{})
	d.Iterations = errIterations{Iterations: db.NewMemoryIterations(), failSession: "near", err: wantErr}
	far := sibling("far", "0.9.0", schema.AgentCompleteReasonSuccess, testNow)
	d.Sessions.Insert(ctx, far)
	d.Iterations.Insert(ctx, schema.AgentIteration{
		ID:           far.SuccessIteration,
		SessionID:    far.ID,
		Status:       schema.AgentIterationStatusSuccess,
		Strategy:     &schema.StrategyOneOf{ManualStrategy: &rebuild.ManualStrategy{Build: "npm pack"}},
		PolicyResult: &schema.PolicyResult{Status: schema.PolicyStatusApproved},
	})
	d.Sessions.Insert(ctx, sibling("near", "0.9.9", schema.AgentCompleteReasonSuccess, testNow))
	target := rebuild.Target{Ecosystem: "npm", Package: "p", Version: "1.0.0", Artifact: "p-1.0.0.tgz"}
	if seed, err := d.seedFor(ctx, target); !errors.Is(err, wantErr) || seed != nil {
		t.Fatalf("seedFor() = (%+v, %v), want (nil, %v)", seed, err, wantErr)
	}
}

// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package scheduler

import (
	"math"
	"time"

	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
)

// Stage is a rung on the escalation ladder: one automated way of attempting a
// rebuild, each more expensive than the last.
type Stage string

const (
	// StageReplay re-runs a known or promoted strategy with no inference.
	// Approved agent wins transition here for attestation, while new
	// campaigns start at StageInfer.
	StageReplay Stage = "replay"
	// StageInfer runs heuristic inference plus a build.
	StageInfer Stage = "infer"
	// StageAgent runs the multi-iteration LLM agent. Rationed.
	StageAgent Stage = "agent"
)

// stages orders the ladder, cheapest first.
var stages = []Stage{StageReplay, StageInfer, StageAgent}

// Next returns the stage after s. The second return is false when s is the
// last (or an unknown) stage, meaning nothing more expensive is left to try.
func (s Stage) Next() (Stage, bool) {
	for i, cur := range stages[:len(stages)-1] {
		if cur == s {
			return stages[i+1], true
		}
	}
	return "", false
}

// Outcome is the classification of a single attempt. Exactly one applies.
type Outcome string

const (
	OutcomePending   Outcome = ""          // no terminal result yet
	OutcomeAttested  Outcome = "ATTESTED"  // reproduced, an attestation exists
	OutcomePromoted  Outcome = "PROMOTED"  // agent reproduced and approved, queued for replay attestation
	OutcomeHeld      Outcome = "HELD"      // agent reproduced but held by automated safety policy
	OutcomeTransient Outcome = "TRANSIENT" // throttle or infra flake, retry same stage
	OutcomeFailure   Outcome = "FAILURE"   // ran and failed, escalate
	OutcomeOversize  Outcome = "OVERSIZE"  // the repository exceeds the stage's size limit, triage
	OutcomeGaveUp    Outcome = "GAVE_UP"   // agent stopped at its closest build, triage
)

// State tracks where a campaign sits in the dispatch workflow.
type State string

const (
	StateQueued      State = "QUEUED"       // eligible for dispatch at Stage
	StateInFlight    State = "INFLIGHT"     // dispatched, awaiting outcome
	StateNeedsTriage State = "NEEDS_TRIAGE" // automated stages exhausted, awaiting a human
	StateDone        State = "DONE"         // attested
)

// Campaign is the queue-state document for one package version working
// through the escalation ladder. Document ID is TargetID(Target()).
type Campaign struct {
	Ecosystem string `firestore:"ecosystem,omitempty"`
	Package   string `firestore:"package,omitempty"`
	Version   string `firestore:"version,omitempty"`
	Artifact  string `firestore:"artifact,omitempty"`

	Stage    Stage   `firestore:"stage,omitempty"` // next stage to run
	State    State   `firestore:"state,omitempty"`
	Outcome  Outcome `firestore:"outcome,omitempty"`
	Attempts int     `firestore:"attempts,omitempty"`
	Retries  int     `firestore:"retries,omitempty"` // same-stage transient retries

	LastRunID         string `firestore:"last_run_id,omitempty"`
	LastSession       string `firestore:"last_session,omitempty"`
	PromotedSession   string `firestore:"promoted_session,omitempty"`
	PromotedIteration string `firestore:"promoted_iteration,omitempty"`
	TriageReason      string `firestore:"triage_reason,omitempty"`
	Jumbo             bool   `firestore:"jumbo,omitempty"` // stages get room for a large repo

	Score     float64   `firestore:"score,omitempty"`      // the version's priority, copied at enqueue
	Published time.Time `firestore:"published,omitempty"`  // DispatchOrder derives recency from this at read time, so the boost decays while the campaign waits
	Origin    string    `firestore:"origin,omitempty"`     // which admission enqueued it: OriginFeed, or empty for the ranked export
	NotBefore time.Time `firestore:"not_before,omitempty"` // skip ingestion and first attempt until this time

	DispatchedAt time.Time `firestore:"dispatched_at,omitempty"`
	Updated      time.Time `firestore:"updated,omitempty"`
}

// OriginFeed marks a campaign admitted from a release feed.
const OriginFeed = "feed"

// DispatchOrder is the queue position of a campaign as of now, highest first.
// Importance and recency multiply rather than add so that a stale version of a
// critical package and a fresh version of an unimportant one both stay ranked
// below a fresh version of a critical one.
func (c Campaign) DispatchOrder(now time.Time, k, tauHours float64) float64 {
	return c.Score * Freshness(c.Published, now, k, tauHours)
}

func (c Campaign) Target() rebuild.Target {
	return rebuild.Target{
		Ecosystem: rebuild.Ecosystem(c.Ecosystem),
		Package:   c.Package,
		Version:   c.Version,
		Artifact:  c.Artifact,
	}
}

// Default freshness parameters, shared by enqueue-time admission and
// dispatch-time ordering so the two rank alike.
const (
	DefaultFreshnessK        = 3
	DefaultFreshnessTauHours = 120
)

// Freshness returns the recency boost for a campaign: 1 + k*exp(-age/tau), so
// new releases spike and decay into the backlog. An unknown publish time or a
// non-positive tauHours yields 1.
func Freshness(published, now time.Time, k, tauHours float64) float64 {
	if published.IsZero() || tauHours <= 0 {
		return 1
	}
	age := now.Sub(published).Hours()
	if age < 0 {
		age = 0
	}
	return 1 + k*math.Exp(-age/tauHours)
}

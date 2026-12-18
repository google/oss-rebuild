// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package agentapiservice

import (
	"bytes"
	"context"
	"crypto"
	"log"
	"time"

	"cloud.google.com/go/storage"
	"github.com/google/oss-rebuild/internal/buildcheck"
	"github.com/google/oss-rebuild/internal/db"
	"github.com/google/oss-rebuild/internal/httpegress"
	"github.com/google/oss-rebuild/internal/httpx"
	"github.com/google/oss-rebuild/internal/verifier"
	"github.com/google/oss-rebuild/pkg/act/api"
	"github.com/google/oss-rebuild/pkg/build"
	"github.com/google/oss-rebuild/pkg/rebuild/meta"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/google/oss-rebuild/pkg/rebuild/schema"
	"github.com/google/oss-rebuild/pkg/rebuild/stability"
	"github.com/google/uuid"
	"github.com/pkg/errors"
	"google.golang.org/grpc/codes"
)

type AgentCreateIterationDeps struct {
	Sessions            db.Sessions
	Iterations          db.Iterations
	GCSClient           *storage.Client
	Executor            build.Executor
	BuildProject        string
	BuildServiceAccount string
	MetadataBucket      string
	PrebuildConfig      rebuild.PrebuildConfig
	HTTPClient          httpx.BasicClient
}

// Session states that refuse a new iteration.
var (
	errSessionNotRunning = errors.New("session is not running")
	errIterationLimit    = errors.New("session reached its iteration limit")
)

// reserveIteration claims the session's next iteration number: the session
// must be RUNNING and below MaxIterations. The returned session carries the
// claimed number as IterationCount. The agent is not trusted to number or
// bound its own iterations.
func reserveIteration(ctx context.Context, sessions db.Sessions, sessionID string, now time.Time) (schema.AgentSession, error) {
	var session schema.AgentSession
	err := sessions.Mutate(ctx, sessionID, func(s *schema.AgentSession) (bool, error) {
		if s.Status != schema.AgentSessionStatusRunning {
			return false, errSessionNotRunning
		}
		if s.IterationCount >= s.MaxIterations {
			return false, errIterationLimit
		}
		s.IterationCount++
		s.Updated = now
		session = *s
		return true, nil
	})
	switch {
	case err == nil:
		return session, nil
	case errors.Is(err, db.ErrNotFound):
		return session, api.AsStatus(codes.NotFound, errors.New("session not found"))
	case errors.Is(err, errSessionNotRunning), errors.Is(err, errIterationLimit):
		return session, api.AsStatus(codes.FailedPrecondition, errors.Wrap(err, sessionID))
	default:
		return session, api.AsStatus(codes.Internal, errors.Wrap(err, "reserving iteration"))
	}
}

func AgentCreateIteration(ctx context.Context, req schema.AgentCreateIterationRequest, deps *AgentCreateIterationDeps) (*schema.AgentCreateIterationResponse, error) {
	if req.SessionID == "" {
		return nil, api.AsStatus(codes.InvalidArgument, errors.New("session_id required"))
	}
	if req.Strategy == nil {
		return nil, api.AsStatus(codes.InvalidArgument, errors.New("strategy is required"))
	}
	strategy, err := req.Strategy.Strategy()
	if err != nil {
		return nil, api.AsStatus(codes.InvalidArgument, errors.Wrap(err, "invalid strategy"))
	}
	probeClient, err := httpegress.WithoutRedirects(deps.HTTPClient)
	if err != nil {
		return nil, api.AsStatus(codes.Internal, errors.Wrap(err, "making probe client"))
	}
	obliviousID := uuid.New().String()
	iterTime := time.Now().UTC()
	iterationID := iterTime.Format(time.RFC3339Nano)
	session, err := reserveIteration(ctx, deps.Sessions, req.SessionID, iterTime)
	if err != nil {
		return nil, err
	}
	iteration := schema.AgentIteration{
		ID:           iterationID,
		SessionID:    req.SessionID,
		Number:       session.IterationCount,
		Strategy:     req.Strategy,
		ObliviousID:  obliviousID,
		Status:       schema.AgentIterationStatusPending,
		Usage:        req.Usage, // preserved across the status updates below
		AgentVersion: req.AgentVersion,
		Created:      iterTime,
		Updated:      iterTime,
	}
	// A failed insert leaves the reserved number unused.
	if err := deps.Iterations.Insert(ctx, iteration); err != nil {
		return nil, api.AsStatus(codes.Internal, errors.Wrap(err, "creating iteration record"))
	}
	// Use GCB executor to plan and execute the build using Target from session
	store, err := rebuild.NewGCSStoreFromClient(context.WithValue(ctx, rebuild.RunID, obliviousID), deps.GCSClient, "gs://"+deps.MetadataBucket)
	if err != nil {
		return nil, api.AsStatus(codes.Internal, errors.Wrap(err, "creating GCS store"))
	}
	// Build tool URLs using prebuild bucket configuration
	toolURLs := map[build.ToolType]string{
		build.TimewarpTool: "gs://" + deps.PrebuildConfig.Bucket + "/" + deps.PrebuildConfig.Dir + "/timewarp",
		build.GSUtilTool:   "gs://" + deps.PrebuildConfig.Bucket + "/" + deps.PrebuildConfig.Dir + "/gsutil_writeonly",
		build.ProxyTool:    "gs://" + deps.PrebuildConfig.Bucket + "/" + deps.PrebuildConfig.Dir + "/proxy",
	}
	var authRequired []string
	if deps.PrebuildConfig.Auth {
		authRequired = append(authRequired, "gs://"+deps.PrebuildConfig.Bucket)
	}
	input := rebuild.Input{
		Target:   session.Target,
		Strategy: strategy,
	}
	h, err := deps.Executor.Start(ctx, input, build.Options{
		BuildID:         obliviousID,
		UseTimewarp:     meta.AllRebuilders[input.Target.Ecosystem].UsesTimewarp(input),
		UseNetworkProxy: true,
		Timeout:         buildTimeout(req.BuildTimeoutSeconds),
		Resources: build.Resources{
			AssetStore:       store,
			ToolURLs:         toolURLs,
			ToolAuthRequired: authRequired,
			BaseImageConfig:  build.DefaultBaseImageConfig(),
		},
	})
	if err != nil {
		return nil, api.AsStatus(codes.Internal, errors.Wrap(err, "starting build"))
	}
	// Update iteration with build details
	iteration.Status = schema.AgentIterationStatusBuilding
	iteration.Updated = time.Now().UTC()
	err = deps.Iterations.Update(ctx, iteration)
	if err != nil {
		return nil, api.AsStatus(codes.Internal, errors.Wrap(err, "updating iteration status"))
	}
	// NOTE: For now, we block and wait for the build to complete
	result, buildErr := h.Wait(ctx)

	var exactMatch, stabilizedMatch bool
	var diffSummary string
	var policyResult *schema.PolicyResult
	if buildErr == nil && result.Error == nil {
		hashes := []crypto.Hash{crypto.SHA256}
		stabilizers, err := stability.StabilizersForTarget(session.Target)
		if err != nil {
			return nil, api.AsStatus(codes.Internal, errors.Wrap(err, "getting stabilizers for target"))
		}

		rebuilder, ok := meta.AllRebuilders[session.Target.Ecosystem]
		if !ok {
			return nil, api.AsStatus(codes.InvalidArgument, errors.New("unsupported ecosystem"))
		}
		mux := meta.NewRegistryMux(deps.HTTPClient)
		upstreamURI, err := rebuilder.UpstreamURL(ctx, session.Target, mux)
		if err != nil {
			return nil, api.AsStatus(codes.Internal, errors.Wrap(err, "getting upstream url"))
		}

		rb, up, err := verifier.SummarizeArtifacts(ctx, store, session.Target, upstreamURI, hashes, stabilizers)
		if err != nil {
			return nil, api.AsStatus(codes.Internal, errors.Wrap(err, "summarizing artifacts"))
		}
		exactMatch = bytes.Equal(rb.Hash.Sum(nil), up.Hash.Sum(nil))
		stabilizedMatch = bytes.Equal(rb.StabilizedHash.Sum(nil), up.StabilizedHash.Sum(nil))
		if !exactMatch && !stabilizedMatch {
			// A diff-summary failure is non-fatal: the mismatch itself is
			// still reported below.
			if s, derr := verifier.DiffSummary(ctx, store, session.Target, upstreamURI); derr != nil {
				log.Printf("summarizing artifact diff: %v", derr)
			} else {
				diffSummary = s
			}
		} else {
			policyResult = buildcheck.Evaluate(ctx, session.Target, strategy, buildcheck.EvaluateDeps{
				Store:          store,
				Rebuilder:      rebuilder,
				Mux:            mux,
				PrebuildBucket: deps.PrebuildConfig.Bucket,
				HTTPClient:     probeClient,
			})
		}
	}

	// Update iteration with result
	iteration.Updated = time.Now().UTC()
	if buildErr != nil {
		iteration.Status = schema.AgentIterationStatusError
		iteration.Result = &schema.AgentBuildResult{
			BuildSuccess: false,
			ErrorMessage: buildErr.Error(),
		}
	} else if result.Error != nil {
		iteration.Status = schema.AgentIterationStatusFailed
		iteration.Result = &schema.AgentBuildResult{
			BuildSuccess: false,
			ErrorMessage: result.Error.Error(),
		}
	} else if !exactMatch && !stabilizedMatch {
		msg := "rebuild content mismatch"
		if diffSummary != "" {
			msg += "\n\n" + verifier.DiffSummaryPreamble + "\n" + diffSummary + "\n" + verifier.MismatchGuidance
		}
		iteration.Status = schema.AgentIterationStatusFailed
		iteration.Result = &schema.AgentBuildResult{
			BuildSuccess: false,
			ErrorMessage: msg,
		}
	} else {
		iteration.Status = schema.AgentIterationStatusSuccess
		iteration.PolicyResult = policyResult
		iteration.Result = &schema.AgentBuildResult{
			BuildSuccess: true,
			ErrorMessage: "",
		}
	}
	// A caller that gave up on the build still leaves its result recorded.
	if err := deps.Iterations.Update(context.WithoutCancel(ctx), iteration); err != nil {
		return nil, api.AsStatus(codes.Internal, errors.Wrap(err, "updating iteration with result"))
	}
	respIter := iteration
	respIter.PolicyResult = nil // server-side only, not needed by the agent
	return &schema.AgentCreateIterationResponse{
		IterationID: iterationID,
		ObliviousID: obliviousID,
		Iteration:   &respIter,
	}, nil
}

// buildTimeoutMin keeps a build sized from a quick VM run from failing on
// the pool's slower start.
const buildTimeoutMin = 10 * time.Minute

func buildTimeout(seconds int) time.Duration {
	if seconds <= 0 {
		return schema.AgentBuildTimeoutMax
	}
	return min(max(time.Duration(seconds)*time.Second, buildTimeoutMin), schema.AgentBuildTimeoutMax)
}

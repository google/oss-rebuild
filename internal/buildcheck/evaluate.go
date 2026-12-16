// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package buildcheck

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/google/oss-rebuild/pkg/proxy/netlog"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/google/oss-rebuild/pkg/rebuild/schema"
	"github.com/pkg/errors"
)

// maxNetlogBytes bounds how much of netlog.json is read into memory during
// automated approval evaluation.
const maxNetlogBytes = 64 << 20 // 64 MiB

var errNetlogTooLarge = errors.New("netlog exceeds size limit")

// EvaluateDeps configures Evaluate.
type EvaluateDeps struct {
	Store          rebuild.ReadOnlyAssetStore
	Rebuilder      rebuild.Rebuilder
	Mux            rebuild.RegistryMux
	PrebuildBucket string
}

// Evaluate runs deterministic strategy shape and network log verification. It
// returns a PolicyResult summarizing whether the build is APPROVED or HELD and
// the bounded reasons why.
func Evaluate(ctx context.Context, t rebuild.Target, strategy rebuild.Strategy, deps EvaluateDeps) *schema.PolicyResult {
	res := &schema.PolicyResult{
		Status:    schema.PolicyStatusHeld,
		Evaluated: time.Now().UTC(),
	}
	if strategy == nil {
		res.Reasons = []string{"missing_strategy"}
		return res
	}
	inst, err := strategy.GenerateFor(t, defaultBuildEnv)
	if err != nil {
		res.Reasons = verifyStrategy(t, strategy, rebuild.Instructions{}, err, StrategyOptions{}).Reasons
		return res
	}
	var diags diagnostics
	registryRepos, err := resolveRegistryRepos(ctx, t, deps.Rebuilder, deps.Mux)
	if err != nil {
		diags.add("repo_lookup_error:" + err.Error())
	}
	stratVerdict := verifyStrategy(t, strategy, inst, nil, StrategyOptions{
		RegistryRepos: registryRepos,
	})
	for _, r := range stratVerdict.Reasons {
		diags.add(r)
	}
	if act, err := readNetlog(ctx, deps.Store, t); errors.Is(err, errNetlogTooLarge) {
		diags.add("netlog_too_large")
	} else if err != nil {
		diags.add("netlog_read_error:" + err.Error())
	} else {
		nv := VerifyNetlog(t, inst.Location, *act, NetlogOptions{
			PrebuildBucket: deps.PrebuildBucket,
		})
		for _, r := range nv.Reasons {
			diags.add(r)
		}
	}
	res.Reasons = diags.reasons
	if len(diags.reasons) == 0 {
		res.Status = schema.PolicyStatusApproved
	}
	return res
}

func readNetlog(ctx context.Context, store rebuild.ReadOnlyAssetStore, t rebuild.Target) (*netlog.NetworkActivityLog, error) {
	if store == nil {
		return nil, errors.New("missing netlog store")
	}
	rc, err := store.Reader(ctx, rebuild.ProxyNetlogAsset.For(t))
	if err != nil {
		return nil, errors.Wrap(err, "opening netlog")
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, maxNetlogBytes+1))
	if err != nil {
		return nil, errors.Wrap(err, "reading netlog")
	}
	if len(raw) > maxNetlogBytes {
		return nil, errNetlogTooLarge
	}
	var act netlog.NetworkActivityLog
	if err := json.Unmarshal(raw, &act); err != nil {
		return nil, errors.Wrap(err, "decoding netlog")
	}
	return &act, nil
}

func resolveRegistryRepos(ctx context.Context, t rebuild.Target, rebuilder rebuild.Rebuilder, mux rebuild.RegistryMux) ([]string, error) {
	if rebuilder == nil {
		return nil, nil
	}
	repo, err := rebuilder.InferRepo(ctx, t, mux)
	if err != nil {
		return nil, err
	}
	return appendCanonicalRepo(nil, repo), nil
}

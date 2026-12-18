// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package buildcheck

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/oss-rebuild/internal/httpx"
	"github.com/google/oss-rebuild/internal/netclassify"
	"github.com/google/oss-rebuild/internal/uri"
	"github.com/google/oss-rebuild/pkg/proxy/netlog"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/google/oss-rebuild/pkg/rebuild/schema"
	"github.com/pkg/errors"
)

const (
	maxRepoRedirectHops = 5
	repoRedirectTimeout = 10 * time.Second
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
	HTTPClient     httpx.BasicClient // must not follow redirects so probes see each hop
}

// Evaluate runs deterministic strategy shape and network log verification for
// a completed, successful build. It returns a PolicyResult summarizing whether
// the build is APPROVED or HELD and the bounded reasons why.
//
// NOTE: Callers must only invoke Evaluate after the build succeeds.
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
	registryRepos, err := resolveRegistryRepos(ctx, deps.HTTPClient, t, inst.Location.Repo, deps.Rebuilder, deps.Mux)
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

func resolveRegistryRepos(ctx context.Context, client httpx.BasicClient, t rebuild.Target, stratRepo string, rebuilder rebuild.Rebuilder, mux rebuild.RegistryMux) ([]string, error) {
	if rebuilder == nil {
		return nil, nil
	}
	repo, err := rebuilder.InferRepo(ctx, t, mux)
	if err != nil {
		return nil, err
	}
	repos := appendCanonicalRepo(nil, repo)
	if client != nil && len(repos) > 0 && stratRepo != "" && !matchesCanonicalRepo(stratRepo, repos) {
		if resolved := resolveRenamedRepo(ctx, client, repos[0], stratRepo); resolved != "" {
			repos = appendCanonicalRepo(repos, resolved)
		}
	}
	return repos, nil
}

func resolveRenamedRepo(ctx context.Context, client httpx.BasicClient, repoURI, stratRepo string) string {
	host, _ := canonicalGitRepo(repoURI)
	wantHost, wantPath := canonicalGitRepo(stratRepo)
	if host == "" || host != wantHost || !slices.Contains(uri.CommonRepoHosts, host) {
		return ""
	}
	want := "https://" + wantHost + wantPath
	probeCtx, cancel := context.WithTimeout(ctx, repoRedirectTimeout)
	defer cancel()
	current := repoURI
	for range maxRepoRedirectHops {
		req, err := http.NewRequestWithContext(probeCtx, http.MethodHead, current, nil)
		if err != nil {
			return ""
		}
		resp, err := client.Do(req)
		if err != nil {
			return ""
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMovedPermanently && resp.StatusCode != http.StatusPermanentRedirect {
			return ""
		}
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		if loc == "" {
			return ""
		}
		nextURL, err := req.URL.Parse(loc)
		if err != nil {
			return ""
		}
		next := validateSameHostRepoURL(host, nextURL)
		if next == "" || strings.EqualFold(next, current) {
			return ""
		}
		if strings.EqualFold(next, want) {
			return next
		}
		current = next
	}
	return ""
}

func validateSameHostRepoURL(wantHost string, u *url.URL) string {
	if u == nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ""
	}
	if !strings.EqualFold(u.Host, wantHost) && !strings.EqualFold(u.Host, wantHost+":443") {
		return ""
	}
	rawPath := strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(u.EscapedPath()), "/"), ".git")
	p, ok := netclassify.CleanPath(rawPath)
	if !ok {
		return ""
	}
	candidate := wantHost + p
	if uri.FindCommonRepo(candidate) != candidate {
		return ""
	}
	return "https://" + candidate
}

// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package apiservice

import (
	"bytes"
	"context"
	"crypto"
	"encoding/json"
	"io"
	"log"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/google/oss-rebuild/internal/api/inferenceservice"
	"github.com/google/oss-rebuild/internal/buildcheck"
	"github.com/google/oss-rebuild/internal/cache"
	"github.com/google/oss-rebuild/internal/db"
	"github.com/google/oss-rebuild/internal/gitx"
	"github.com/google/oss-rebuild/internal/httpegress"
	"github.com/google/oss-rebuild/internal/httpx"
	"github.com/google/oss-rebuild/internal/verifier"
	"github.com/google/oss-rebuild/pkg/act/api"
	"github.com/google/oss-rebuild/pkg/attestation"
	"github.com/google/oss-rebuild/pkg/build"
	"github.com/google/oss-rebuild/pkg/builddef"
	"github.com/google/oss-rebuild/pkg/changelog"
	"github.com/google/oss-rebuild/pkg/rebuild/meta"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/google/oss-rebuild/pkg/rebuild/schema"
	"github.com/google/oss-rebuild/pkg/rebuild/stability"
	"github.com/google/oss-rebuild/pkg/stabilize"
	"github.com/google/uuid"
	"github.com/pkg/errors"
	"github.com/secure-systems-lab/go-securesystemslib/dsse"
	"google.golang.org/grpc/codes"
)

// TODO: LocalMetadataStore and DebugStoreBuilder can be combined into a layered AssetStore.
type RebuildPackageDeps struct {
	HTTPClient                 httpx.BasicClient
	Attempts                   db.Attempts
	Sessions                   db.Sessions
	Iterations                 db.Iterations
	Signer                     *dsse.EnvelopeSigner
	Verifier                   *dsse.EnvelopeVerifier
	Executor                   build.Executor
	PrebuildConfig             rebuild.PrebuildConfig
	ServiceRepo                rebuild.Location
	PrebuildRepo               rebuild.Location
	BuildDefRepo               rebuild.Location
	PublishForLocalServiceRepo bool
	AttestationStore           rebuild.AssetStore
	LocalMetadataStore         rebuild.LocatableAssetStore
	DebugStoreBuilder          func(ctx context.Context) (rebuild.AssetStore, error)
	RemoteMetadataStoreBuilder func(ctx context.Context, uuid string) (rebuild.LocatableAssetStore, error)
	OverwriteAttestations      bool // TODO: Remove in favor of req.OverwriteMode
	InferStub                  api.StubFn[schema.InferenceRequest, schema.StrategyOneOf]
	JumboInferStub             api.StubFn[schema.InferenceRequest, schema.StrategyOneOf] // takes JUMBO/too-large inferences, nil sends everything to InferStub
	InferVersionStub           api.StubFn[schema.VersionRequest, schema.VersionResponse] // resolves inference /version for provenance
	JumboInferVersionStub      api.StubFn[schema.VersionRequest, schema.VersionResponse] // resolves jumbo inference /version for provenance
}

type repoEntry struct {
	// BuildDefinition found in the build def repo.
	schema.BuildDefinition
	// BuildDefLoc is the repo where the build def was accessed.
	BuildDefLoc rebuild.Location
}

// resolution is getStrategy's result.
type resolution struct {
	Strategy  rebuild.Strategy
	Entry     *repoEntry           // consulted build def entry, nil when no repo was used
	Inference *schema.InferenceRun // set iff inference ran
	Agent     *schema.AgentRun     // set iff promoted from an agent iteration
	InferTime time.Duration        // duration of the inference call, zero when inference didn't run
}

// Provenance derives the strategy provenance from the resolution's inputs.
// - Definition when the entry contributed a strategy or hint
// - Inference when inference ran
// - Agent when promoted from an approved agent iteration.
func (r *resolution) Provenance() *schema.StrategyProvenance {
	p := &schema.StrategyProvenance{Inference: r.Inference, Agent: r.Agent}
	if r.Entry != nil && r.Entry.BuildDefinition.StrategyOneOf != nil {
		p.Definition = &schema.SourceLocation{
			Repository: r.Entry.BuildDefLoc.Repo,
			Ref:        r.Entry.BuildDefLoc.Ref,
			Path:       r.Entry.BuildDefLoc.Dir,
		}
	}
	return p
}

// getAgentStrategy loads a server-approved agent iteration for promotion.
func getAgentStrategy(ctx context.Context, deps *RebuildPackageDeps, t rebuild.Target, sessionID, iterID string) (*resolution, error) {
	if deps.Sessions == nil || deps.Iterations == nil {
		return nil, api.AsStatus(codes.FailedPrecondition, errors.New("agent promotion stores are not configured"))
	}
	session, err := deps.Sessions.Get(ctx, sessionID)
	if err != nil {
		return nil, errors.Wrap(err, "loading agent session")
	}
	if session.Target != t {
		return nil, api.AsStatus(codes.InvalidArgument, errors.New("agent session target mismatch"))
	}
	iter, err := deps.Iterations.Get(ctx, db.IterationKey{SessionID: sessionID, ID: iterID})
	if err != nil {
		return nil, errors.Wrap(err, "loading agent iteration")
	}
	if iter.Status != schema.AgentIterationStatusSuccess || iter.Strategy == nil {
		return nil, api.AsStatus(codes.FailedPrecondition, errors.New("agent iteration is not a successful build"))
	}
	if iter.PolicyResult == nil || iter.PolicyResult.Status != schema.PolicyStatusApproved {
		return nil, api.AsStatus(codes.FailedPrecondition, errors.New("agent iteration is not approved for promotion"))
	}
	strategy, err := iter.Strategy.Strategy()
	if err != nil {
		return nil, errors.Wrap(err, "parsing agent strategy")
	}
	inst, err := strategy.GenerateFor(t, rebuild.BuildEnv{TimewarpHost: "localhost:8080"})
	if err != nil {
		return nil, errors.Wrap(err, "rendering agent strategy")
	}
	if inst.Requires.Privileged {
		return nil, api.AsStatus(codes.FailedPrecondition, errors.New("agent promotion held: privileged_build"))
	}
	return &resolution{
		Strategy: strategy,
		Agent: &schema.AgentRun{
			SessionID:   sessionID,
			IterationID: iterID,
			Version:     iter.AgentVersion,
		},
	}, nil
}

// getStrategy determines which strategy we should execute. If a build def repo was used, that data will be included as repoEntry.
func getStrategy(ctx context.Context, deps *RebuildPackageDeps, t rebuild.Target, fromRepo bool, hint schema.SizeHint) (*resolution, error) {
	var strategy rebuild.Strategy
	var entry *repoEntry
	var inference *schema.InferenceRun
	ireq := schema.InferenceRequest{
		Ecosystem: t.Ecosystem,
		Package:   t.Package,
		Version:   t.Version,
		Artifact:  t.Artifact,
	}
	if fromRepo {
		var sparseDirs []string
		if deps.BuildDefRepo.Dir != "." {
			sparseDirs = append(sparseDirs, deps.BuildDefRepo.Dir)
		}
		cloneOpts := git.CloneOptions{
			URL:           deps.BuildDefRepo.Repo,
			ReferenceName: plumbing.ReferenceName(deps.BuildDefRepo.Ref),
			Depth:         1,
			NoCheckout:    true,
		}
		if gitx.IsSSMURL(cloneOpts.URL) {
			auth, err := gitx.GCPBasicAuth(ctx)
			if err != nil {
				return nil, errors.Wrap(err, "getting GCP auth for SSM repo")
			}
			cloneOpts.Auth = auth
		}
		defs, err := builddef.NewBuildDefinitionSetFromGit(ctx, &builddef.GitBuildDefinitionSetOptions{
			CloneOptions: cloneOpts,
			RelativePath: deps.BuildDefRepo.Dir,
			// TODO: Limit this further to only the target's path we want.
			SparseCheckoutDirs: sparseDirs,
		})
		if err != nil {
			return nil, errors.Wrap(err, "creating build definition repo reader")
		}
		pth, _ := defs.Path(ctx, t)
		entry = &repoEntry{
			BuildDefLoc: rebuild.Location{
				Repo: deps.BuildDefRepo.Repo,
				Ref:  defs.Ref().String(),
				Dir:  pth,
			},
		}
		entry.BuildDefinition, err = defs.Get(ctx, t)
		if err != nil {
			return nil, errors.Wrap(err, "accessing build definition")
		}
		if entry.BuildDefinition.StrategyOneOf != nil {
			defnStrategy, err := entry.BuildDefinition.Strategy()
			if err != nil {
				return nil, errors.Wrap(err, "accessing strategy")
			}
			if hint, ok := defnStrategy.(*rebuild.LocationHint); ok && hint != nil {
				ireq.StrategyHint = &schema.StrategyOneOf{LocationHint: hint}
			} else {
				strategy = defnStrategy
			}
		}
	}
	var inferTime time.Duration
	if strategy == nil {
		var version string
		router := inferenceservice.Router{
			Standard: withVersion(deps.InferStub, deps.InferVersionStub, &version),
			Jumbo:    withVersion(deps.JumboInferStub, deps.JumboInferVersionStub, &version),
		}
		inferStart := time.Now()
		s, err := router.Infer(ctx, ireq, hint)
		if err != nil {
			// TODO: Surface better error than Internal.
			return nil, errors.Wrap(err, "fetching inference")
		}
		inferTime = time.Since(inferStart)
		strategy, err = s.Strategy()
		if err != nil {
			return nil, errors.Wrap(err, "reading strategy")
		}
		inference = &schema.InferenceRun{Version: version}
	}
	return &resolution{Strategy: strategy, Entry: entry, Inference: inference, InferTime: inferTime}, nil
}

// withVersion stores a service's version in version before each call to it. A
// rollout between the two can misattribute it. A nil infer stays nil.
func withVersion(infer api.StubFn[schema.InferenceRequest, schema.StrategyOneOf], ver api.StubFn[schema.VersionRequest, schema.VersionResponse], version *string) api.StubFn[schema.InferenceRequest, schema.StrategyOneOf] {
	if infer == nil {
		return nil
	}
	return func(ctx context.Context, req schema.InferenceRequest) (*schema.StrategyOneOf, error) {
		vr, err := ver(ctx, schema.VersionRequest{})
		if err != nil {
			return nil, errors.Wrap(err, "fetching version")
		}
		*version = vr.Version
		return infer(ctx, req)
	}
}

func buildAndAttest(ctx context.Context, deps *RebuildPackageDeps, mux rebuild.RegistryMux, a verifier.Attestor, t rebuild.Target, strategy rebuild.Strategy, entry *repoEntry, agent *schema.AgentRun, sizeHint schema.SizeHint, useProxy bool, useSyscallMonitor bool, timeout time.Duration, mode schema.OverwriteMode) (timings *rebuild.BuildTimings, err error) {
	var probeClient httpx.BasicClient
	if agent != nil {
		probeClient, err = httpegress.WithoutRedirects(deps.HTTPClient)
		if err != nil {
			return timings, api.AsStatus(codes.FailedPrecondition, errors.Wrap(err, "making probe client"))
		}
	}
	debugStore, err := deps.DebugStoreBuilder(ctx)
	if err != nil {
		return timings, errors.Wrap(err, "creating debug store")
	}
	obID := uuid.New().String()
	remoteMetadata, err := deps.RemoteMetadataStoreBuilder(ctx, obID)
	if err != nil {
		return timings, errors.Wrap(err, "creating rebuild store")
	}
	stabilizers, err := stability.StabilizersForTarget(t)
	if err != nil {
		return timings, errors.Wrap(err, "getting stabilizers for target")
	}
	if entry != nil && len(entry.BuildDefinition.CustomStabilizers) > 0 {
		customStabilizers, err := stabilize.CreateCustomStabilizers(entry.BuildDefinition.CustomStabilizers, t.ArchiveType())
		if err != nil {
			return timings, errors.Wrap(err, "creating stabilizers")
		}
		stabilizers = append(stabilizers, customStabilizers...)
	}
	var buildDefRepo rebuild.Location
	var buildDef *schema.BuildDefinition
	if entry != nil {
		buildDefRepo = entry.BuildDefLoc
		buildDef = &entry.BuildDefinition
	}
	rebuilder, ok := meta.AllRebuilders[t.Ecosystem]
	if !ok {
		return timings, api.AsStatus(codes.InvalidArgument, errors.New("unsupported ecosystem"))
	}
	toolURLs := map[build.ToolType]string{
		build.TimewarpTool:         "gs://" + path.Join(deps.PrebuildConfig.Bucket, deps.PrebuildConfig.Dir, "timewarp"),
		build.GSUtilTool:           "gs://" + path.Join(deps.PrebuildConfig.Bucket, deps.PrebuildConfig.Dir, "gsutil_writeonly"),
		build.ProxyTool:            "gs://" + path.Join(deps.PrebuildConfig.Bucket, deps.PrebuildConfig.Dir, "proxy"),
		build.TetragonSysgraphTool: "gs://" + path.Join(deps.PrebuildConfig.Bucket, deps.PrebuildConfig.Dir, "tetragon_sysgraph"),
	}
	var authRequired []string
	if deps.PrebuildConfig.Auth {
		authRequired = append(authRequired, "gs://"+deps.PrebuildConfig.Bucket)
	}
	buildStore := rebuild.NewMixedAssetStore(map[rebuild.AssetType]rebuild.LocatableAssetStore{
		rebuild.ContainerImageAsset:     remoteMetadata,
		rebuild.PostBuildContainerAsset: remoteMetadata,
		rebuild.RebuildAsset:            remoteMetadata,
		rebuild.TetragonLogAsset:        remoteMetadata,
		rebuild.SysgraphAsset:           remoteMetadata,
		rebuild.ProxyNetlogAsset:        remoteMetadata,
		rebuild.DockerfileAsset:         deps.LocalMetadataStore,
		rebuild.BuildInfoAsset:          deps.LocalMetadataStore,
		rebuild.DebugLogsAsset:          remoteMetadata,
	})
	in := rebuild.Input{
		Target:   t,
		Strategy: strategy,
	}
	h, err := deps.Executor.Start(ctx, in, build.Options{
		BuildID:           obID,
		Timeout:           timeout,
		SizeHint:          sizeHint,
		UseTimewarp:       meta.AllRebuilders[t.Ecosystem].UsesTimewarp(in),
		UseNetworkProxy:   useProxy,
		UseSyscallMonitor: useSyscallMonitor,
		RecordTimings:     true,
		Resources: build.Resources{
			AssetStore:       buildStore,
			ToolURLs:         toolURLs,
			ToolAuthRequired: authRequired,
			BaseImageConfig:  build.DefaultBaseImageConfig(),
		},
	})
	if err != nil {
		return timings, api.AsStatus(codes.Internal, errors.Wrap(err, "starting build"))
	}
	// Even if we fail, try to copy theses assets to the debug store.
	defer func() {
		for _, a := range []rebuild.AssetType{rebuild.DockerfileAsset, rebuild.BuildInfoAsset} {
			rebuild.AssetCopy(ctx, debugStore, deps.LocalMetadataStore, a.For(t))
		}
		if useProxy {
			rebuild.AssetCopy(ctx, debugStore, remoteMetadata, rebuild.ProxyNetlogAsset.For(t))
		}
	}()
	result, err := h.Wait(ctx)
	if err != nil {
		return timings, errors.Wrap(err, "waiting for build")
	}
	// Failed builds still carry whatever phase timings were extracted.
	timings = result.Timings
	if result.Error != nil {
		return timings, errors.Wrap(result.Error, "executing rebuild")
	}
	upstreamURI, err := rebuilder.UpstreamURL(ctx, t, mux)
	if err != nil {
		return timings, errors.Wrap(err, "getting upstream url")
	}
	hashes := []crypto.Hash{crypto.SHA256}
	rb, up, err := verifier.SummarizeArtifacts(ctx, remoteMetadata, t, upstreamURI, hashes, stabilizers)
	if err != nil {
		return timings, errors.Wrap(err, "comparing artifacts")
	}
	exactMatch := bytes.Equal(rb.Hash.Sum(nil), up.Hash.Sum(nil))
	stabilizedMatch := bytes.Equal(rb.StabilizedHash.Sum(nil), up.StabilizedHash.Sum(nil))
	if !exactMatch && !stabilizedMatch {
		return timings, api.AsStatus(codes.FailedPrecondition, errors.New("rebuild content mismatch"))
	}
	var agentRunID string
	if agent != nil {
		check := buildcheck.Evaluate(ctx, t, strategy, buildcheck.EvaluateDeps{
			Store:          remoteMetadata,
			Rebuilder:      rebuilder,
			Mux:            mux,
			PrebuildBucket: deps.PrebuildConfig.Bucket,
			HTTPClient:     probeClient,
		})
		if check.Status != schema.PolicyStatusApproved {
			return timings, api.AsStatus(codes.FailedPrecondition, errors.Errorf("agent promotion held: %s", strings.Join(check.Reasons, ", ")))
		}
		agentRunID = agent.SessionID
	}
	if u, err := url.Parse(deps.ServiceRepo.Repo); err != nil {
		return timings, errors.Wrap(err, "bad ServiceRepo URL")
	} else if (u.Scheme == "file" || u.Scheme == "") && !deps.PublishForLocalServiceRepo {
		return timings, errors.New("disallowed file:// ServiceRepo URL")
	}
	eqStmt, buildStmt, err := verifier.CreateAttestations(ctx, t, buildDef, strategy, obID, rb, up, deps.LocalMetadataStore, deps.ServiceRepo, deps.PrebuildRepo, buildDefRepo, deps.PrebuildConfig, mode, agentRunID)
	if err != nil {
		return timings, errors.Wrap(err, "creating attestations")
	}
	if err := a.PublishBundle(ctx, t, eqStmt, buildStmt); err != nil {
		return timings, errors.Wrap(err, "publishing bundle")
	}
	return timings, nil
}

func rebuildPackage(ctx context.Context, req schema.RebuildPackageRequest, deps *RebuildPackageDeps) (*schema.Verdict, error) {
	t := rebuild.Target{Ecosystem: req.Ecosystem, Package: req.Package, Version: req.Version, Artifact: req.Artifact}
	ctx = context.WithValue(ctx, rebuild.HTTPBasicClientID, deps.HTTPClient)
	mux := meta.NewRegistryMux(httpx.NewCachedClient(deps.HTTPClient, &cache.CoalescingMemoryCache[string, []byte]{}))
	v := schema.Verdict{
		Target: t,
	}
	signer := verifier.InTotoEnvelopeSigner{EnvelopeSigner: deps.Signer}
	a := verifier.Attestor{Store: deps.AttestationStore, Signer: signer, AllowOverwrite: deps.OverwriteAttestations}
	// Check that, if one exists, the existing attestation should be overwritten.
	if exists, err := a.BundleExists(ctx, t); err != nil {
		v.Message = errors.Wrap(err, "checking existing bundle").Error()
		return &v, nil
	} else if exists {
		allow := false
		switch req.OverwriteMode {
		case schema.OverwriteForce:
			allow = true
		case schema.OverwriteServiceUpdate:
			r, err := deps.AttestationStore.Reader(ctx, rebuild.AttestationBundleAsset.For(t))
			if err != nil {
				v.Message = errors.Wrap(err, "reading existing bundle").Error()
				return &v, nil
			}
			defer r.Close()
			bundleData, err := io.ReadAll(r)
			if err != nil {
				v.Message = errors.Wrap(err, "reading bundle data").Error()
				return &v, nil
			}
			bundle, err := attestation.NewBundle(ctx, bundleData, deps.Verifier)
			if err != nil {
				v.Message = errors.Wrap(err, "parsing attestation bundle").Error()
				return &v, nil
			}
			rebuildAtt, err := attestation.FilterForOne[attestation.RebuildAttestation](
				bundle,
				attestation.WithBuildType(attestation.BuildTypeRebuildV01),
			)
			if err != nil {
				v.Message = errors.Wrap(err, "overwrite denied: no rebuild attestation in bundle").Error()
				return &v, nil
			}
			prevVersion := rebuildAtt.Predicate.BuildDefinition.InternalParameters.ServiceSource.Ref
			// NOTE: We could pull the changelog from the repo at head in the future
			// so we should keep ServiceRepo.Ref as the upper limit instead of
			// just comparing the max changelog entry with prevVersion.
			if !changelog.EntryOnInterval(prevVersion, deps.ServiceRepo.Ref) {
				// NOTE: AsStatus is used here even with the immediate coercion to
				// string with the intent of moving this logic into a Stub.
				v.Message = api.AsStatus(codes.AlreadyExists, errors.New("overwrite denied: no service updates found")).Error()
				return &v, nil
			}
			allow = true
		case "":
			allow = false
		default:
			log.Printf("Unknown OverwriteMode: %s", req.OverwriteMode)
			allow = false
		}
		if !allow {
			v.Message = api.AsStatus(codes.AlreadyExists, errors.New("conflict with existing attestation bundle")).Error()
			return &v, nil
		}
		a.AllowOverwrite = true
	} else { // Bundle doesn't exist
		switch req.OverwriteMode {
		case schema.OverwriteForce:
			// Allow overwrite but empty out the value to omit from the attestation.
			req.OverwriteMode = schema.OverwriteMode("")
		case schema.OverwriteServiceUpdate:
			v.Message = api.AsStatus(codes.FailedPrecondition, errors.New("overwrite denied: no attestation to overwrite")).Error()
			return &v, nil
		}
		// NOTE: This ensures racing rebuilds won't result in multiple attestations being written.
		a.AllowOverwrite = false
	}
	var res *resolution
	useProxy := req.UseNetworkProxy
	if req.AgentSessionID != "" && req.AgentIterationID != "" {
		var err error
		res, err = getAgentStrategy(ctx, deps, t, req.AgentSessionID, req.AgentIterationID)
		if err != nil {
			v.Message = errors.Wrap(err, "getting agent strategy").Error()
			return &v, nil
		}
		useProxy = true
	} else {
		var err error
		res, err = getStrategy(ctx, deps, t, req.UseRepoDefinition, req.SizeHint)
		if err != nil {
			v.Message = errors.Wrap(err, "getting strategy").Error()
			return &v, nil
		}
	}
	v.Provenance = res.Provenance()
	if res.Strategy != nil {
		v.StrategyOneof = schema.NewStrategyOneOf(res.Strategy)
	}
	timings, err := buildAndAttest(ctx, deps, mux, a, t, res.Strategy, res.Entry, res.Agent, req.SizeHint, useProxy, req.UseSyscallMonitor, req.BuildTimeout, req.OverwriteMode)
	v.Timings = rebuild.Timings{Build: timings}
	if res.Inference != nil {
		v.Timings.Infer = &res.InferTime
	}
	if err != nil {
		v.Message = errors.Wrap(err, "executing rebuild").Error()
	}
	return &v, nil
}

func RebuildPackage(ctx context.Context, req schema.RebuildPackageRequest, deps *RebuildPackageDeps) (*schema.Verdict, error) {
	started := time.Now().UTC()
	ctx = context.WithValue(ctx, rebuild.RunID, req.ID)

	target := rebuild.Target{Ecosystem: req.Ecosystem, Package: req.Package, Version: req.Version, Artifact: req.Artifact}

	attempt := schema.RebuildAttempt{
		Ecosystem:       string(target.Ecosystem),
		Package:         target.Package,
		Version:         target.Version,
		Artifact:        target.Artifact,
		Status:          schema.RebuildStatusRunning,
		ExecutorVersion: deps.ServiceRepo.Ref,
		RunID:           req.ID,
		Started:         started,
		Created:         time.Now().UTC(),
		Updated:         time.Now().UTC(),
	}
	if err := deps.Attempts.Upsert(ctx, attempt); err != nil {
		return nil, errors.Wrap(err, "initial write to db")
	}

	finish := func(status schema.RebuildStatus) {
		attempt.Status = status
		attempt.Finished = time.Now().UTC()
		attempt.Updated = time.Now().UTC()
		// We use a background context for the terminal write to ensure it completes
		// even if the request context is cancelled.
		if err := deps.Attempts.Update(context.Background(), attempt); err != nil {
			log.Printf("failed to write terminal RebuildAttempt %s (status=%s): %v", req.ID, status, err)
		}
	}

	v, err := rebuildPackage(ctx, req, deps)
	if v != nil {
		// Attempts that exited before strategy resolution keep nil provenance.
		attempt.Provenance = v.Provenance
	}
	if err != nil {
		attempt.Message = errors.Wrap(err, "executing rebuild").Error()
		finish(schema.RebuildStatusError)
		return nil, err
	}

	var dockerfile string
	r, err := deps.LocalMetadataStore.Reader(ctx, rebuild.DockerfileAsset.For(v.Target))
	if err == nil {
		if b, err := io.ReadAll(r); err == nil {
			dockerfile = string(b)
		} else {
			log.Println("Failed to load dockerfile:", err)
		}
	}
	var bi rebuild.BuildInfo
	r, err = deps.LocalMetadataStore.Reader(ctx, rebuild.BuildInfoAsset.For(v.Target))
	if err == nil {
		if err = json.NewDecoder(r).Decode(&bi); err != nil {
			log.Println("Failed to load build info:", err)
		}
	}

	attempt.Success = v.Message == ""
	attempt.Message = v.Message
	attempt.Strategy = v.StrategyOneof
	attempt.BuildTimings = v.Timings.Build
	attempt.Dockerfile = dockerfile
	attempt.BuildID = bi.BuildID
	attempt.ObliviousID = bi.ObliviousID
	attempt.Costs = attemptCosts(ctx, deps, v, bi, req.SizeHint)

	status := schema.RebuildStatusSuccess
	if !attempt.Success {
		if errors.Is(ctx.Err(), context.Canceled) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			status = schema.RebuildStatusCancelled
		} else if strings.Contains(v.Message, "rebuild content mismatch") {
			status = schema.RebuildStatusFailure
		} else {
			status = schema.RebuildStatusError
		}
	}
	finish(status)

	return v, nil
}

// attemptCosts assembles a summary of resource costs associated with the rebuild.
// When no costs are incurred (e.g. build never ran), returns nil. Asset sizes
// are computed best-effort: absent/inaccessible assets leave the byte fields
// unset.
func attemptCosts(ctx context.Context, deps *RebuildPackageDeps, v *schema.Verdict, bi rebuild.BuildInfo, sizeHint schema.SizeHint) *schema.AttemptCosts {
	var costs schema.AttemptCosts
	if v.Timings.Infer != nil {
		costs.InferenceSeconds = v.Timings.Infer.Seconds()
	}
	if !bi.BuildStart.IsZero() && !bi.BuildEnd.IsZero() {
		costs.BuilderSeconds = bi.BuildEnd.Sub(bi.BuildStart).Seconds()
	}
	if bi.ObliviousID != "" {
		if store, err := deps.RemoteMetadataStoreBuilder(ctx, bi.ObliviousID); err != nil {
			log.Printf("building store for asset sizes: %v", err)
		} else if ss, ok := store.(rebuild.StatAssetStore); ok {
			costs.ArtifactBytes = assetBytes(ctx, ss, rebuild.RebuildAsset.For(v.Target))
			costs.ContainerBytes = assetBytes(ctx, ss, rebuild.ContainerImageAsset.For(v.Target)) +
				assetBytes(ctx, ss, rebuild.PostBuildContainerAsset.For(v.Target))
			costs.LogsBytes = assetBytes(ctx, ss, rebuild.DebugLogsAsset.For(v.Target))
		}
	}
	if costs == (schema.AttemptCosts{}) {
		return nil
	}
	costs.BuilderPool = sizeHint
	return &costs
}

// assetBytes reports a stored asset's size, zero when absent or unmeasurable.
func assetBytes(ctx context.Context, s rebuild.StatAssetStore, a rebuild.Asset) int64 {
	info, err := s.Stat(ctx, a)
	if err != nil {
		if !errors.Is(err, rebuild.ErrAssetNotFound) {
			log.Printf("statting %s: %v", a.Type, err)
		}
		return 0
	}
	return info.Bytes
}

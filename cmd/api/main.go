// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"path"
	"sync"

	"cloud.google.com/go/firestore"
	kms "cloud.google.com/go/kms/apiv1"
	"cloud.google.com/go/pubsub/v2"
	"cloud.google.com/go/storage"
	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/memfs"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/google/oss-rebuild/internal/api/apiservice"
	"github.com/google/oss-rebuild/internal/api/inferenceservice"
	"github.com/google/oss-rebuild/internal/api/snapshotservice"
	"github.com/google/oss-rebuild/internal/billyx"
	"github.com/google/oss-rebuild/internal/buildinfo"
	"github.com/google/oss-rebuild/internal/db"
	"github.com/google/oss-rebuild/internal/httpegress"
	"github.com/google/oss-rebuild/internal/serviceid"
	"github.com/google/oss-rebuild/internal/snapshot"
	"github.com/google/oss-rebuild/internal/uri"
	"github.com/google/oss-rebuild/pkg/act/api"
	buildgcb "github.com/google/oss-rebuild/pkg/build/gcb"
	"github.com/google/oss-rebuild/pkg/gcb"
	"github.com/google/oss-rebuild/pkg/kmsdsse"
	"github.com/google/oss-rebuild/pkg/rebuild/meta"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/google/oss-rebuild/pkg/rebuild/schema"
	"github.com/pkg/errors"
	"github.com/secure-systems-lab/go-securesystemslib/dsse"
	"google.golang.org/api/cloudbuild/v1"
	"google.golang.org/api/idtoken"
	"google.golang.org/api/run/v2"
)

var (
	project               = flag.String("project", "", "GCP Project ID for storage and build resources")
	location              = flag.String("location", "", "GCP location for resources")
	aiLocation            = flag.String("ai-location", "global", "Vertex AI location for agent model calls (Gemini 3.x models only serve from 'global')")
	buildRemoteIdentity   = flag.String("build-remote-identity", "", "Identity from which to run remote rebuilds")
	inferenceURL          = flag.String("inference-url", "", "URL of the inference service")
	jumboInferenceURL     = flag.String("jumbo-inference-url", "", "URL of the inference service for large repositories, if configured")
	signingKeyVersion     = flag.String("signing-key-version", "", "Resource name of the signing CryptoKeyVersion")
	metadataBucket        = flag.String("metadata-bucket", "", "GCS bucket for rebuild artifacts")
	attestationBucket     = flag.String("attestation-bucket", "", "GCS bucket to which to publish rebuild attestation")
	logsBucket            = flag.String("logs-bucket", "", "GCS bucket for rebuild logs")
	debugStorage          = flag.String("debug-storage", "", "if provided, the location in which rebuild debug info should be stored")
	prebuildBucket        = flag.String("prebuild-bucket", "", "GCS bucket from which prebuilt build tools are stored")
	prebuildVersion       = flag.String("prebuild-version", "", "golang version identifier of the prebuild binary builds")
	prebuildAuth          = flag.Bool("prebuild-auth", false, "whether to authenticate requests to the prebuild tools bucket")
	buildDefRepo          = flag.String("build-def-repo", "", "repository for build definitions")
	buildDefRepoDir       = flag.String("build-def-repo-dir", ".", "relpath within the build definitions repository")
	overwriteAttestations = flag.Bool("overwrite-attestations", false, "whether to overwrite existing attestations when writing to GCS")
	blockLocalRepoPublish = flag.Bool("block-local-repo-publish", true, "whether to prevent attestation publishing when the BuildRepo property points to a file:// URI")
	gcbPrivatePoolName    = flag.String("gcb-private-pool-name", "", "Resoure name of GCB private pool to use, if configured")
	gcbPrivatePoolRegion  = flag.String("gcb-private-pool-region", "", "GCP location to use for GCB private pool builds, if configured. Note: This should generally be the same as the region where the private pool is located.")
	agentJobName          = flag.String("agent-job-name", "", "Name of the pre-created Cloud Run Job for AI agent")
	agentAPIURL           = flag.String("agent-api-url", "", "URL of the agent API service")
	gitCacheURL           = flag.String("git-cache-url", "", "URL of the git-cache service, forwarded to agent jobs so inference routes clones through it")
	cratesRegistryURL     = flag.String("crates-registry-service-url", "", "URL of the crates registry service, forwarded to agent jobs so inference can resolve crate index commits")
	agentMaxRepoBytes     = flag.Int64("agent-max-repo-bytes", 0, "git-cache fetch budget in bytes forwarded to agent jobs (0 = no limit)")
	agentSessionsBucket   = flag.String("agent-sessions-bucket", "", "GCS bucket for agent session data")
	agentMetadataBucket   = flag.String("agent-metadata-bucket", "", "GCS bucket for agent build metadata")
	agentLogsBucket       = flag.String("agent-logs-bucket", "", "GCS bucket for agent build logs")
	agentTimeoutSeconds   = flag.Int("agent-timeout-seconds", 3600, "Seconds to allow agent to run")
	rebuildJobName        = flag.String("rebuild-job-name", "", "Name of the pre-created Cloud Run Job for rebuilds")
	buildTopic            = flag.String("build-topic", "", "Pub/Sub topic the build workers pull extended rebuilds from. Empty runs each extended rebuild as a rebuild job execution")
	analyticsURI          = flag.String("analytics-uri", "", "URI for snapshots (supported schemes: gs, file). Empty disables the /snapshot endpoints")
	signalsDBURI          = flag.String("signals-db-uri", "", "URI the signal database publishes under, ingested at rollup and consulted by feed admission (supported schemes: gs, file). Empty skips signal ingest and refuses feed admission")
	port                  = flag.Int("port", 8080, "port on which to serve")
)

var httpcfg = httpegress.Config{}

func makeKMSSignerVerifier(ctx context.Context, cryptoKeyVersion string) (*dsse.EnvelopeSigner, *dsse.EnvelopeVerifier, error) {
	kc, err := kms.NewKeyManagementClient(ctx)
	if err != nil {
		return nil, nil, errors.Wrap(err, "creating KMS client")
	}
	kmsSignerVerifier, err := kmsdsse.NewCloudKMSSignerVerifier(ctx, kc, cryptoKeyVersion)
	if err != nil {
		return nil, nil, errors.Wrap(err, "creating Cloud KMS signer/verifier")
	}
	dsseSigner, err := dsse.NewEnvelopeSigner(kmsSignerVerifier)
	if err != nil {
		return nil, nil, errors.Wrap(err, "creating envelope signer")
	}
	// Create verifiers for both new (gcpkms://) and legacy (https://) keyid formats
	// to support verification of existing attestations with legacy keyids
	legacyVerifier := kmsdsse.NewLegacyKeyIDVerifier(kmsSignerVerifier)
	dsseVerifier, err := dsse.NewEnvelopeVerifier(kmsSignerVerifier, legacyVerifier)
	if err != nil {
		return nil, nil, errors.Wrap(err, "creating envelope verifier")
	}
	return dsseSigner, dsseVerifier, nil
}

func RebuildPackageInit(ctx context.Context) (*apiservice.RebuildPackageDeps, error) {
	var d apiservice.RebuildPackageDeps
	var err error
	d.HTTPClient, err = httpegress.MakeClient(ctx, httpcfg)
	if err != nil {
		return nil, errors.Wrap(err, "making http client")
	}
	firestoreClient, err := firestore.NewClient(ctx, *project)
	if err != nil {
		return nil, errors.Wrap(err, "creating firestore client")
	}
	d.Attempts = db.NewFirestoreAttempts(firestoreClient)
	d.Sessions = db.NewFirestoreSessions(firestoreClient)
	d.Iterations = db.NewFirestoreIterations(firestoreClient)
	d.Signer, d.Verifier, err = makeKMSSignerVerifier(ctx, *signingKeyVersion)
	if err != nil {
		return nil, errors.Wrap(err, "creating signer/verifier")
	}
	svc, err := cloudbuild.NewService(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "creating CloudBuild service")
	}
	plannerConfig := buildgcb.PlannerConfig{
		ServiceAccount:  *buildRemoteIdentity,
		AllowPrivileged: true,
	}
	gcsClient, err := storage.NewClient(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "creating GCS client")
	}
	executorConfig := buildgcb.ExecutorConfig{
		Project:        *project,
		ServiceAccount: *buildRemoteIdentity,
		LogsBucket:     *logsBucket,
		LogsClientFunc: buildgcb.GCSLogsClient(gcsClient),
		Client:         nil, // Defined depending on gcbPrivatePoolName
	}
	if *gcbPrivatePoolName != "" {
		executorConfig.Client = gcb.NewRegionalClient(svc, *gcbPrivatePoolRegion)
		executorConfig.PrivatePool = &gcb.PrivatePoolConfig{
			Name:   *gcbPrivatePoolName,
			Region: *gcbPrivatePoolRegion,
		}
		executorConfig.JumboPool = &gcb.PrivatePoolConfig{
			Name:   (*gcbPrivatePoolName) + "-jumbo",
			Region: *gcbPrivatePoolRegion,
		}
	} else {
		executorConfig.Client = gcb.NewClient(svc)
	}
	executorConfig.Planner = buildgcb.NewPlanner(plannerConfig)
	d.Executor, err = buildgcb.NewExecutor(executorConfig)
	if err != nil {
		return nil, errors.Wrap(err, "creating GCB executor")
	}
	d.ServiceRepo, err = serviceid.ParseLocation(buildinfo.Repo, buildinfo.Version)
	if err != nil {
		return nil, errors.Wrap(err, "parsing service location")
	}
	d.PublishForLocalServiceRepo = !*blockLocalRepoPublish
	// TODO: Should we require/support a separate repo here?
	d.PrebuildRepo, err = serviceid.ParseLocation(buildinfo.Repo, *prebuildVersion)
	if err != nil {
		return nil, errors.Wrap(err, "parsing prebuild location")
	}
	d.PrebuildConfig.Bucket = *prebuildBucket
	d.PrebuildConfig.Auth = *prebuildAuth
	// NOTE: The subdir will match the version identifier used for the service version.
	d.PrebuildConfig.Dir = d.PrebuildRepo.Ref
	buildDefRepo, err := uri.CanonicalizeRepoURI(*buildDefRepo)
	if err != nil {
		return nil, errors.Wrap(err, "canonicalizing build def repo")
	}
	d.BuildDefRepo = rebuild.Location{
		Repo: buildDefRepo,
		Ref:  plumbing.Main.String(),
		Dir:  path.Clean(*buildDefRepoDir),
	}
	d.AttestationStore, err = rebuild.NewGCSStore(context.WithValue(ctx, rebuild.RunID, ""), "gs://"+*attestationBucket)
	if err != nil {
		return nil, errors.Wrap(err, "creating attestation uploader")
	}
	d.LocalMetadataStore = rebuild.NewFilesystemAssetStore(memfs.New())
	// TODO: This can be optional once LocalMetadata and DebugStore are combined into a cached store.
	if *debugStorage == "" {
		return nil, errors.New("debug-storage must be set")
	}
	d.DebugStoreBuilder = func(ctx context.Context) (rebuild.AssetStore, error) {
		if ctx.Value(rebuild.RunID) == nil {
			return nil, errors.New("RunID must be set in the context")
		}
		return rebuild.DebugStoreFromContext(context.WithValue(ctx, rebuild.DebugStoreID, *debugStorage))
	}
	d.RemoteMetadataStoreBuilder = func(ctx context.Context, uuid string) (rebuild.LocatableAssetStore, error) {
		return rebuild.NewGCSStore(context.WithValue(ctx, rebuild.RunID, uuid), "gs://"+*metadataBucket)
	}
	d.OverwriteAttestations = *overwriteAttestations
	if d.InferStub, d.InferVersionStub, err = apiservice.InferStubs(ctx, *inferenceURL); err != nil {
		return nil, err
	}
	if *jumboInferenceURL != "" {
		if d.JumboInferStub, d.JumboInferVersionStub, err = apiservice.InferStubs(ctx, *jumboInferenceURL); err != nil {
			return nil, err
		}
	}
	return &d, nil
}

func InferInit(ctx context.Context) (*apiservice.InferDeps, error) {
	var d apiservice.InferDeps
	var err error
	if d.Router.Standard, _, err = apiservice.InferStubs(ctx, *inferenceURL); err != nil {
		return nil, err
	}
	if *jumboInferenceURL != "" {
		if d.Router.Jumbo, _, err = apiservice.InferStubs(ctx, *jumboInferenceURL); err != nil {
			return nil, err
		}
	}
	return &d, nil
}

func CreateRebuildOpInit(ctx context.Context) (*apiservice.CreateRebuildOpDeps, error) {
	var d apiservice.CreateRebuildOpDeps
	var err error
	d.Project = *project
	d.Location = *location
	d.JobName = *rebuildJobName
	fsClient, err := firestore.NewClient(ctx, *project)
	if err != nil {
		return nil, errors.Wrap(err, "creating firestore client")
	}
	d.Attempts = db.NewFirestoreAttempts(fsClient)
	runService, err := run.NewService(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "creating Cloud Run service")
	}
	d.RunJob = func(ctx context.Context, name string, req *run.GoogleCloudRunV2RunJobRequest) (*run.GoogleLongrunningOperation, error) {
		return runService.Projects.Locations.Jobs.Run(name, req).Context(ctx).Do()
	}
	d.DepsConfig = schema.RebuildDepsConfig{
		Host:                       httpcfg.Host,
		AssetBucket:                *metadataBucket,
		BuildProject:               *project,
		FirestoreProject:           *project,
		InferenceURL:               *inferenceURL,
		JumboInferenceURL:          *jumboInferenceURL,
		SigningKeyVersion:          *signingKeyVersion,
		PublishForLocalServiceRepo: !*blockLocalRepoPublish,
		OverwriteAttestations:      *overwriteAttestations,
		AttestationBucket:          *attestationBucket,
		DebugStorage:               *debugStorage,
		LogsBucket:                 *logsBucket,
		PrebuildRepo:               buildinfo.Repo,
		PrebuildRef:                *prebuildVersion,
		PrebuildAuth:               *prebuildAuth,
		PrebuildBucket:             *prebuildBucket,
		BuildDefRepo:               *buildDefRepo,
		BuildDefRef:                plumbing.Main.String(),
		BuildDefDir:                path.Clean(*buildDefRepoDir),
		BuildRemoteIdentity:        *buildRemoteIdentity,
		GCBPrivatePoolName:         *gcbPrivatePoolName,
		GCBPrivatePoolRegion:       *gcbPrivatePoolRegion,
	}
	d.DepsFunc = func(ctx context.Context, rdc *schema.RebuildDepsConfig) (*apiservice.RebuildPackageDeps, error) {
		deps, err := apiservice.MakeRebuildPackageDeps(ctx, rdc)
		if err != nil {
			return nil, err
		}
		deps.ServiceRepo, err = serviceid.ParseLocation(buildinfo.Repo, buildinfo.Version)
		if err != nil {
			return nil, errors.Wrap(err, "parsing service location")
		}
		return deps, nil
	}
	if *buildTopic != "" {
		publisher, err := buildPublisher()
		if err != nil {
			return nil, err
		}
		d.Enqueue = func(ctx context.Context, task apiservice.BuildTask) error {
			b, err := json.Marshal(task)
			if err != nil {
				return err
			}
			_, err = publisher.Publish(ctx, &pubsub.Message{Data: b}).Get(ctx)
			return err
		}
	}
	return &d, nil
}

// buildPublisher is process-wide because Deps are built per request and a
// publisher batches across requests.
var buildPublisher = sync.OnceValues(func() (*pubsub.Publisher, error) {
	client, err := pubsub.NewClient(context.Background(), *project)
	if err != nil {
		return nil, errors.Wrap(err, "creating pubsub client")
	}
	return client.Publisher(*buildTopic), nil
})

func GetRebuildOpInit(ctx context.Context) (*apiservice.GetRebuildOpDeps, error) {
	var d apiservice.GetRebuildOpDeps
	fsClient, err := firestore.NewClient(ctx, *project)
	if err != nil {
		return nil, errors.Wrap(err, "creating firestore client")
	}
	d.Reader = apiservice.NewRebuildView(db.NewFirestoreAttempts(fsClient))
	return &d, nil
}

func VersionInit(ctx context.Context) (*apiservice.VersionDeps, error) {
	var d apiservice.VersionDeps
	{
		u, err := url.Parse(*inferenceURL)
		if err != nil {
			return nil, errors.Wrap(err, "parsing inference URL")
		}
		runclient, err := idtoken.NewClient(ctx, *inferenceURL)
		if err != nil {
			return nil, errors.Wrap(err, "initializing inference client")
		}
		d.InferenceVersionStub = api.StubFromHandler(runclient, u.JoinPath("version"), inferenceservice.Version)
	}
	return &d, nil
}

func CreateRunInit(ctx context.Context) (*apiservice.CreateRunDeps, error) {
	var d apiservice.CreateRunDeps
	firestoreClient, err := firestore.NewClient(ctx, *project)
	if err != nil {
		return nil, errors.Wrap(err, "creating firestore client")
	}
	d.Runs = db.NewFirestoreRuns(firestoreClient)
	return &d, nil
}

func AgentCreateInit(ctx context.Context) (*apiservice.AgentCreateDeps, error) {
	var d apiservice.AgentCreateDeps
	fs, err := firestore.NewClient(ctx, *project)
	if err != nil {
		return nil, errors.Wrap(err, "creating firestore client")
	}
	d.Sessions = db.NewFirestoreSessions(fs)
	d.RunService, err = run.NewService(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "creating Cloud Run service")
	}
	d.Project = *project
	d.Location = *location
	d.AILocation = *aiLocation
	d.AgentJobName = *agentJobName
	d.AgentAPIURL = *agentAPIURL
	d.GitCacheURL = *gitCacheURL
	d.CratesRegistryURL = *cratesRegistryURL
	d.AgentMaxRepoBytes = *agentMaxRepoBytes
	d.InferenceURL = *inferenceURL
	d.JumboInferenceURL = *jumboInferenceURL
	d.AgentTimeoutSeconds = *agentTimeoutSeconds
	d.SessionsBucket = *agentSessionsBucket
	d.MetadataBucket = *agentMetadataBucket
	d.LogsBucket = *agentLogsBucket
	if *agentAPIURL != "" {
		// Scratch-mode sessions allocate their scratch VM up front and hand
		// the agent its handle. Availability is ultimately governed by the
		// agent API's --scratch-enabled.
		u, err := url.Parse(*agentAPIURL)
		if err != nil {
			return nil, errors.Wrap(err, "parsing agent API URL")
		}
		agentAPIClient, err := idtoken.NewClient(ctx, *agentAPIURL)
		if err != nil {
			return nil, errors.Wrap(err, "initializing agent API client")
		}
		d.ScratchCreateStub = api.Stub[schema.ScratchCreateRequest, schema.Scratch](agentAPIClient, u.JoinPath("scratch/create"))
		d.ScratchDeleteStub = api.Stub[schema.ScratchDeleteRequest, schema.ScratchDeleteResponse](agentAPIClient, u.JoinPath("scratch/delete"))
	}
	if *prebuildVersion != "" {
		prebuildRepo, err := serviceid.ParseLocation(buildinfo.Repo, *prebuildVersion)
		if err != nil {
			return nil, errors.Wrap(err, "parsing prebuild location")
		}
		// NOTE: The subdir matches the version identifier used for the service version.
		d.PrebuildConfig.Dir = prebuildRepo.Ref
	}
	d.PrebuildConfig.Bucket = *prebuildBucket
	d.PrebuildConfig.Auth = *prebuildAuth
	d.Host = httpcfg.Host
	return &d, nil
}

func DispatchInit(ctx context.Context) (*apiservice.DispatchDeps, error) {
	fire, err := firestore.NewClient(ctx, *project)
	if err != nil {
		return nil, errors.Wrap(err, "creating firestore client")
	}
	rebuildDeps, err := CreateRebuildOpInit(ctx)
	if err != nil {
		return nil, err
	}
	agentDeps, err := AgentCreateInit(ctx)
	if err != nil {
		return nil, err
	}
	return &apiservice.DispatchDeps{Firestore: fire, Rebuild: rebuildDeps, Agent: agentDeps}, nil
}

func FeedInit(ctx context.Context) (*apiservice.FeedDeps, error) {
	if *signalsDBURI == "" {
		return nil, errors.New("feed admission requires signals-db-uri")
	}
	dest, err := billyx.NewResolver().DirFS(ctx, *signalsDBURI)
	if err != nil {
		return nil, errors.Wrap(err, "resolving the signal database")
	}
	fire, err := firestore.NewClient(ctx, *project)
	if err != nil {
		return nil, errors.Wrap(err, "creating firestore client")
	}
	client, err := httpegress.MakeClient(ctx, httpcfg)
	if err != nil {
		return nil, errors.Wrap(err, "making http client")
	}
	return &apiservice.FeedDeps{Firestore: fire, Signals: dest, Registry: meta.NewRegistryMux(client)}, nil
}

func SnapshotRollupInit(ctx context.Context) (*snapshotservice.RollupDeps, error) {
	if *analyticsURI == "" {
		return &snapshotservice.RollupDeps{}, nil
	}
	src, err := snapshot.NewFirestoreSource(ctx, *project)
	if err != nil {
		return nil, errors.Wrap(err, "creating snapshot source")
	}
	if *signalsDBURI != "" {
		if src.SignalsDB, err = billyx.NewResolver().DirFS(ctx, *signalsDBURI); err != nil {
			return nil, err
		}
	}
	dest, err := analyticsDest(ctx)
	if err != nil {
		return nil, err
	}
	return &snapshotservice.RollupDeps{
		Source: src,
		Dest:   dest,
		Opts:   snapshot.Options{Project: *project, ToolVersion: buildinfo.Version},
	}, nil
}

// analyticsDest resolves the analytics URI to the filesystem rooted at it.
func analyticsDest(ctx context.Context) (billy.Filesystem, error) {
	return billyx.NewResolver().DirFS(ctx, *analyticsURI)
}

func SnapshotDeltaInit(ctx context.Context) (*snapshotservice.DeltaDeps, error) {
	if *analyticsURI == "" {
		return &snapshotservice.DeltaDeps{}, nil
	}
	src, err := snapshot.NewFirestoreSource(ctx, *project)
	if err != nil {
		return nil, errors.Wrap(err, "creating snapshot source")
	}
	dest, err := analyticsDest(ctx)
	if err != nil {
		return nil, err
	}
	return &snapshotservice.DeltaDeps{Source: src, Dest: dest}, nil
}

func main() {
	httpcfg.RegisterFlags(flag.CommandLine)
	flag.Parse()
	http.HandleFunc("/rebuild", api.Handler(RebuildPackageInit, apiservice.RebuildPackage))
	http.HandleFunc("/rebuild/op/create", api.Handler(CreateRebuildOpInit, apiservice.CreateRebuildOp))
	http.HandleFunc("/rebuild/op/get", api.Handler(GetRebuildOpInit, apiservice.GetRebuildOp))
	http.HandleFunc("/version", api.Handler(VersionInit, apiservice.Version))
	http.HandleFunc("/infer", api.Handler(InferInit, apiservice.Infer))
	http.HandleFunc("/runs", api.Handler(CreateRunInit, apiservice.CreateRun))
	http.HandleFunc("/agent", api.Handler(AgentCreateInit, apiservice.AgentCreate))
	http.HandleFunc("/onboard/dispatch", api.Handler(DispatchInit, apiservice.Dispatch))
	http.HandleFunc("/onboard/feed", api.Handler(FeedInit, apiservice.Feed))
	http.HandleFunc("/snapshot/rollup", api.Handler(SnapshotRollupInit, snapshotservice.Rollup))
	http.HandleFunc("/snapshot/delta", api.Handler(SnapshotDeltaInit, snapshotservice.Delta))
	http.Handle("/readyz", httpegress.ReadyHandler(http.DefaultClient))
	if err := http.ListenAndServe(fmt.Sprintf(":%d", *port), nil); err != nil {
		log.Fatalln(err)
	}
}

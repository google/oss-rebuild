// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
	"cloud.google.com/go/storage"
	"github.com/google/oss-rebuild/internal/api/agentapiservice"
	"github.com/google/oss-rebuild/internal/api/scratchhostservice"
	"github.com/google/oss-rebuild/internal/buildinfo"
	"github.com/google/oss-rebuild/internal/db"
	"github.com/google/oss-rebuild/internal/httpegress"
	"github.com/google/oss-rebuild/internal/httpx"
	"github.com/google/oss-rebuild/internal/serviceid"
	"github.com/google/oss-rebuild/internal/syncx"
	"github.com/google/oss-rebuild/pkg/act/api"
	buildgcb "github.com/google/oss-rebuild/pkg/build/gcb"
	"github.com/google/oss-rebuild/pkg/gcb"
	"github.com/pkg/errors"
	"google.golang.org/api/cloudbuild/v1"
	"google.golang.org/api/idtoken"
)

var (
	project              = flag.String("project", "", "GCP Project ID for storage and build resources")
	buildRemoteIdentity  = flag.String("build-remote-identity", "", "Identity from which to run remote rebuilds")
	logsBucket           = flag.String("logs-bucket", "", "GCS bucket for rebuild logs")
	metadataBucket       = flag.String("metadata-bucket", "", "GCS bucket for rebuild artifacts")
	gcbPrivatePoolName   = flag.String("gcb-private-pool-name", "", "Resource name of GCB private pool to use, if configured")
	gcbPrivatePoolRegion = flag.String("gcb-private-pool-region", "", "GCP location to use for GCB private pool builds, if configured")
	prebuildBucket       = flag.String("prebuild-bucket", "", "GCS bucket from which prebuilt build tools are stored")
	prebuildVersion      = flag.String("prebuild-version", "", "golang version identifier of the prebuild binary builds")
	prebuildAuth         = flag.Bool("prebuild-auth", false, "whether to authenticate requests to the prebuild tools bucket")
	port                 = flag.Int("port", 8080, "port on which to serve")

	// Scratch flags. Gated by --scratch-enabled.
	scratchEnabled       = flag.Bool("scratch-enabled", false, "register the scratch routes")
	scratchZones         = flag.String("scratch-zones", "", "comma-separated, ordered list of GCE zones to try for scratch hosts (required when scratch enabled); first listed is preferred, later zones used only on stockout fallthrough")
	scratchStandardTmpl  = flag.String("scratch-host-standard-template", "", "comma-separated GCE instance template URLs for hosts serving the standard machine class, in preference order: a later one is used only when every zone is out of the earlier ones (required when scratch enabled)")
	scratchJumboTmpl     = flag.String("scratch-host-jumbo-template", "", "comma-separated GCE instance template URLs for hosts serving the jumbo machine class, ordered as for the standard class (optional)")
	scratchStandardIdle  = flag.Int("scratch-host-standard-idle-guests", 0, "guests /scratch/topup keeps room for on standard-class hosts beyond current demand. Zero turns the top-up off")
	scratchStandardSlots = flag.Int("scratch-host-standard-slots", 0, "guests each standard-class host runs, as its startup script sizes it. The top-up counts them on hosts still booting")
	scratchOutputBucket  = flag.String("scratch-output-bucket", "", "GCS bucket the broker writes exec output into (required when --scratch-enabled)")
	scratchIdleThreshold = flag.Duration("scratch-idle-threshold", 30*time.Minute, "scratches whose LastUsed is older than this and that have no in-deadline pending exec are reaped. Also bounds how long a scratch may sit in starting or deleting with no writes before the reaper tears it down")
	scratchOpDeadline    = flag.Duration("scratch-op-deadline", 2*time.Hour, "default and maximum exec duration, stamped on each exec; bounds how long a pending exec exempts its scratch from idle reaping")
	scratchHostPort      = flag.Int("scratch-host-port", 8080, "port the scratch host brokers listen on")
)

var httpcfg = httpegress.Config{}

// commaList splits a comma-separated flag value on commas, trimming
// whitespace and dropping empty entries.
func commaList(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Binary-wide singleton: ScratchCreateInit runs per request, so a
// Deps-owned cooldown would be discarded each call.
var scratchCooldown = agentapiservice.NewZoneCooldown(0)

// Shared, concurrency-safe clients for the *Init funcs to reuse.
var (
	firestoreClient *firestore.Client
	gcsClient       *storage.Client
)

func AgentCreateIterationInit(ctx context.Context) (*agentapiservice.AgentCreateIterationDeps, error) {
	var d agentapiservice.AgentCreateIterationDeps
	d.Sessions = db.NewFirestoreSessions(firestoreClient)
	d.Iterations = db.NewFirestoreIterations(firestoreClient)
	d.GCSClient = gcsClient
	svc, err := cloudbuild.NewService(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "creating CloudBuild service")
	}
	var gcbClient gcb.Client
	var pool *gcb.PrivatePoolConfig
	if *gcbPrivatePoolName != "" {
		pool = &gcb.PrivatePoolConfig{
			Name:   *gcbPrivatePoolName,
			Region: *gcbPrivatePoolRegion,
		}
		gcbClient = gcb.NewRegionalClient(svc, *gcbPrivatePoolRegion)
	} else {
		gcbClient = gcb.NewClient(svc)
	}
	executorConfig := buildgcb.ExecutorConfig{
		Project:            *project,
		ServiceAccount:     *buildRemoteIdentity,
		LogsBucket:         *logsBucket,
		LogsClientFunc:     buildgcb.GCSLogsClient(gcsClient),
		Client:             gcbClient,
		PrivatePool:        pool,
		BuilderName:        fmt.Sprintf("%s@%s", os.Getenv("K_SERVICE"), os.Getenv("K_REVISION")),
		TerminateOnTimeout: true,
	}
	if *gcbPrivatePoolName != "" {
		privatePoolConfig := &gcb.PrivatePoolConfig{
			Name:   *gcbPrivatePoolName,
			Region: *gcbPrivatePoolRegion,
		}
		executorConfig.PrivatePool = privatePoolConfig
	}
	executor, err := buildgcb.NewExecutor(executorConfig)
	if err != nil {
		return nil, errors.Wrap(err, "creating GCB executor")
	}
	d.Executor = executor
	d.BuildProject = *project
	d.BuildServiceAccount = *buildRemoteIdentity
	d.MetadataBucket = *metadataBucket
	if *prebuildVersion != "" {
		prebuildRepo, err := serviceid.ParseLocation(buildinfo.Repo, *prebuildVersion)
		if err != nil {
			return nil, errors.Wrap(err, "parsing prebuild location")
		}
		// NOTE: The subdir will match the version identifier used for the service version.
		d.PrebuildConfig.Dir = prebuildRepo.Ref
	}
	d.PrebuildConfig.Bucket = *prebuildBucket
	d.PrebuildConfig.Auth = *prebuildAuth
	d.HTTPClient, err = httpegress.MakeClient(ctx, httpegress.Config{Host: httpcfg.Host})
	if err != nil {
		return nil, errors.Wrap(err, "making egress client")
	}

	return &d, nil
}

func AgentCompleteInit(ctx context.Context) (*agentapiservice.AgentCompleteDeps, error) {
	var d agentapiservice.AgentCompleteDeps
	d.Sessions = db.NewFirestoreSessions(firestoreClient)
	if *scratchEnabled {
		// Enable eager teardown of scratch-mode sessions' guests.
		d.Scratches = db.NewFirestoreScratch(firestoreClient)
		d.Hosts = scratchHosts(ctx)
		var err error
		if d.GCE, err = agentapiservice.NewComputeGCE(ctx, *project); err != nil {
			return nil, errors.Wrap(err, "compute client")
		}
	}
	return &d, nil
}

// scratchHostClients caches one ID-token client per scratch host.
var scratchHostClients syncx.Map[string, httpx.BasicClient]

// scratchHostDialer dials a scratch host's broker with an ID-token client
// under the host's audience.
func scratchHostDialer(ctx context.Context, hostPort int) agentapiservice.HostDialer {
	return func(host agentapiservice.Instance) (httpx.BasicClient, *url.URL, error) {
		c, ok := scratchHostClients.Load(host.Name)
		if !ok {
			fresh, err := idtoken.NewClient(ctx, scratchhostservice.HostAudience(host.Name))
			if err != nil {
				return nil, nil, errors.Wrap(err, "idtoken client")
			}
			c, _ = scratchHostClients.LoadOrStore(host.Name, fresh)
		}
		u, err := url.Parse(fmt.Sprintf("http://%s:%d", host.InternalIP, hostPort))
		if err != nil {
			return nil, nil, err
		}
		return c, u, nil
	}
}

// scratchHosts returns the host-broker client.
func scratchHosts(ctx context.Context) *agentapiservice.HostClient {
	return &agentapiservice.HostClient{Dial: scratchHostDialer(ctx, *scratchHostPort)}
}

// scratchJumbo returns the jumbo host class, or nil when the deployment
// does not configure one.
func scratchJumbo() *agentapiservice.ClassConfig {
	if *scratchJumboTmpl == "" {
		return nil
	}
	return &agentapiservice.ClassConfig{InstanceTemplates: commaList(*scratchJumboTmpl)}
}

func ScratchCreateInit(ctx context.Context) (*agentapiservice.ScratchCreateDeps, error) {
	gce, err := agentapiservice.NewComputeGCE(ctx, *project)
	if err != nil {
		return nil, errors.Wrap(err, "compute client")
	}
	zones := commaList(*scratchZones)
	if len(zones) == 0 {
		return nil, errors.New("--scratch-zones is required when --scratch-enabled")
	}
	standard := commaList(*scratchStandardTmpl)
	if len(standard) == 0 {
		return nil, errors.New("--scratch-host-standard-template is required when --scratch-enabled")
	}
	return &agentapiservice.ScratchCreateDeps{
		Scratches: db.NewFirestoreScratch(firestoreClient),
		GCE:       gce,
		Standard: agentapiservice.ClassConfig{
			InstanceTemplates: standard,
			Headroom:          *scratchStandardIdle,
			Slots:             *scratchStandardSlots,
		},
		Jumbo:    scratchJumbo(),
		Hosts:    scratchHosts(ctx),
		Zones:    zones,
		Cooldown: scratchCooldown,
	}, nil
}

func ScratchGetInit(ctx context.Context) (*agentapiservice.ScratchGetDeps, error) {
	return &agentapiservice.ScratchGetDeps{Scratches: db.NewFirestoreScratch(firestoreClient)}, nil
}

func ScratchDeleteInit(ctx context.Context) (*agentapiservice.ScratchDeleteDeps, error) {
	gce, err := agentapiservice.NewComputeGCE(ctx, *project)
	if err != nil {
		return nil, errors.Wrap(err, "compute client")
	}
	return &agentapiservice.ScratchDeleteDeps{Scratches: db.NewFirestoreScratch(firestoreClient), Hosts: scratchHosts(ctx), GCE: gce}, nil
}

func ScratchExecCreateInit(ctx context.Context) (*agentapiservice.ScratchExecCreateDeps, error) {
	execs := db.NewFirestoreScratchExecs(firestoreClient)
	return &agentapiservice.ScratchExecCreateDeps{
		Scratches:    db.NewFirestoreScratch(firestoreClient),
		Execs:        execs,
		Dialer:       scratchHostDialer(ctx, *scratchHostPort),
		OutputBucket: *scratchOutputBucket,
		OpTimeout:    *scratchOpDeadline,
		Syncer:       agentapiservice.NewGCSSyncer(gcsClient, *scratchOutputBucket, execs, scratchHostDialer(ctx, *scratchHostPort)),
	}, nil
}

func ScratchExecGetInit(ctx context.Context) (*agentapiservice.ScratchExecGetDeps, error) {
	execs := db.NewFirestoreScratchExecs(firestoreClient)
	return &agentapiservice.ScratchExecGetDeps{
		Scratches: db.NewFirestoreScratch(firestoreClient),
		Execs:     execs,
		Syncer:    agentapiservice.NewGCSSyncer(gcsClient, *scratchOutputBucket, execs, scratchHostDialer(ctx, *scratchHostPort)),
	}, nil
}

func ScratchExecKillInit(ctx context.Context) (*agentapiservice.ScratchExecKillDeps, error) {
	fs, err := firestore.NewClient(ctx, *project)
	if err != nil {
		return nil, errors.Wrap(err, "firestore client")
	}
	return &agentapiservice.ScratchExecKillDeps{
		Scratches: db.NewFirestoreScratch(fs),
		Execs:     db.NewFirestoreScratchExecs(fs),
		Dialer:    scratchHostDialer(ctx, *scratchHostPort),
	}, nil
}

func ScratchReapInit(ctx context.Context) (*agentapiservice.ScratchReapDeps, error) {
	gce, err := agentapiservice.NewComputeGCE(ctx, *project)
	if err != nil {
		return nil, errors.Wrap(err, "compute client")
	}
	execs := db.NewFirestoreScratchExecs(firestoreClient)
	return &agentapiservice.ScratchReapDeps{
		Scratches:     db.NewFirestoreScratch(firestoreClient),
		Execs:         execs,
		GCE:           gce,
		Sessions:      db.NewFirestoreSessions(firestoreClient),
		Syncer:        agentapiservice.NewGCSSyncer(gcsClient, *scratchOutputBucket, execs, scratchHostDialer(ctx, *scratchHostPort)),
		IdleThreshold: *scratchIdleThreshold,
		Hosts:         scratchHosts(ctx),
		Zones:         commaList(*scratchZones),
	}, nil
}

func main() {
	httpcfg.RegisterFlags(flag.CommandLine)
	flag.Parse()
	ctx := context.Background()
	var err error
	firestoreClient, err = firestore.NewClient(ctx, *project)
	if err != nil {
		log.Fatalln(errors.Wrap(err, "creating firestore client"))
	}
	gcsClient, err = storage.NewClient(ctx)
	if err != nil {
		log.Fatalln(errors.Wrap(err, "creating GCS client"))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/agent/session/iteration", api.Handler(AgentCreateIterationInit, agentapiservice.AgentCreateIteration))
	mux.HandleFunc("/agent/session/complete", api.Handler(AgentCompleteInit, agentapiservice.AgentComplete))

	if *scratchEnabled {
		mux.HandleFunc("/scratch/create", api.Handler(ScratchCreateInit, agentapiservice.ScratchCreate))
		mux.HandleFunc("/scratch/get", api.Handler(ScratchGetInit, agentapiservice.ScratchGet))
		mux.HandleFunc("/scratch/delete", api.Handler(ScratchDeleteInit, agentapiservice.ScratchDelete))
		mux.HandleFunc("/scratch/exec/op/create", api.Handler(ScratchExecCreateInit, agentapiservice.ScratchExecCreate))
		mux.HandleFunc("/scratch/exec/op/get", api.Handler(ScratchExecGetInit, agentapiservice.ScratchExecGet))
		mux.HandleFunc("/scratch/exec/op/kill", api.Handler(ScratchExecKillInit, agentapiservice.ScratchExecKill))
		mux.HandleFunc("/scratch/reap", api.Handler(ScratchReapInit, agentapiservice.ScratchReap))
		mux.HandleFunc("/scratch/topup", api.Handler(ScratchCreateInit, agentapiservice.ScratchTopUp))
	}

	mux.Handle("/readyz", httpegress.ReadyHandler(http.DefaultClient))
	if err := http.ListenAndServe(fmt.Sprintf(":%d", *port), mux); err != nil {
		log.Fatalln(err)
	}
}

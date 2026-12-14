// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

// Package schema is a set of utilities for marshalling strategies.
// Currently, schema only supports YAML but we may add protobuf in the future.
package schema

import (
	"encoding/hex"
	"time"

	"github.com/google/oss-rebuild/pkg/act/api"
	"github.com/google/oss-rebuild/pkg/rebuild/cratesio"
	"github.com/google/oss-rebuild/pkg/rebuild/debian"
	"github.com/google/oss-rebuild/pkg/rebuild/maven"
	"github.com/google/oss-rebuild/pkg/rebuild/npm"
	"github.com/google/oss-rebuild/pkg/rebuild/oci"
	"github.com/google/oss-rebuild/pkg/rebuild/pypi"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/google/oss-rebuild/pkg/rebuild/rubygems"
	"github.com/google/oss-rebuild/pkg/rebuild/target"
	debreg "github.com/google/oss-rebuild/pkg/registry/debian"
	"github.com/google/oss-rebuild/pkg/stabilize"
	"github.com/pkg/errors"
)

// StrategyOneOf should contain exactly one strategy.
// The strategies are pointers because omitempty does not treat an empty struct as empty, but it
// does treat nil pointers as empty.
type StrategyOneOf struct {
	LocationHint         *rebuild.LocationHint          `json:"rebuild_location_hint,omitempty" yaml:"rebuild_location_hint,omitempty"`
	PureWheelBuild       *pypi.PureWheelBuild           `json:"pypi_pure_wheel_build,omitempty" yaml:"pypi_pure_wheel_build,omitempty"`
	PlatformWheelBuild   *pypi.PlatformWheelBuild       `json:"pypi_platform_wheel_build,omitempty" yaml:"pypi_platform_wheel_build,omitempty"`
	PyPISdistBuild       *pypi.SdistBuild               `json:"pypi_sdist_build,omitempty" yaml:"pypi_sdist_build,omitempty"`
	NPMPackBuild         *npm.NPMPackBuild              `json:"npm_pack_build,omitempty" yaml:"npm_pack_build,omitempty"`
	NPMCustomBuild       *npm.NPMCustomBuild            `json:"npm_custom_build,omitempty" yaml:"npm_custom_build,omitempty"`
	CratesIOCargoPackage *cratesio.CratesIOCargoPackage `json:"cratesio_cargo_package,omitempty" yaml:"cratesio_cargo_package,omitempty"`
	MavenBuild           *maven.MavenBuild              `json:"maven_build,omitempty" yaml:"maven_build,omitempty"`
	GradleBuild          *maven.GradleBuild             `json:"gradle_build,omitempty" yaml:"gradle_build,omitempty"`
	DebianPackage        *debian.DebianPackage          `json:"debian_package,omitempty" yaml:"debian_package,omitempty"`
	Debrebuild           *debian.Debrebuild             `json:"debrebuild,omitempty" yaml:"debrebuild,omitempty"`
	DebootsnapSbuild     *debian.DebootsnapSbuild       `json:"debootsnap_sbuild,omitempty" yaml:"debootsnap_sbuild,omitempty"`
	GemBuild             *rubygems.GemBuild             `json:"rubygems_gem_build,omitempty" yaml:"rubygems_gem_build,omitempty"`
	DockerfileBuild      *oci.DockerfileBuild           `json:"dockerfile_build,omitempty" yaml:"dockerfile_build,omitempty"`
	ManualStrategy       *rebuild.ManualStrategy        `json:"manual,omitempty" yaml:"manual,omitempty"`
	WorkflowStrategy     *rebuild.WorkflowStrategy      `json:"flow,omitempty" yaml:"flow,omitempty"`
}

// NewStrategyOneOf creates a StrategyOneOf from a rebuild.Strategy, using typecasting to put the strategy in the right place.
func NewStrategyOneOf(s rebuild.Strategy) StrategyOneOf {
	oneof := StrategyOneOf{}
	switch t := s.(type) {
	case *rebuild.LocationHint:
		oneof.LocationHint = t
	case *pypi.PureWheelBuild:
		oneof.PureWheelBuild = t
	case *pypi.PlatformWheelBuild:
		oneof.PlatformWheelBuild = t
	case *pypi.SdistBuild:
		oneof.PyPISdistBuild = t
	case *maven.MavenBuild:
		oneof.MavenBuild = t
	case *maven.GradleBuild:
		oneof.GradleBuild = t
	case *npm.NPMPackBuild:
		oneof.NPMPackBuild = t
	case *npm.NPMCustomBuild:
		oneof.NPMCustomBuild = t
	case *cratesio.CratesIOCargoPackage:
		oneof.CratesIOCargoPackage = t
	case *debian.DebianPackage:
		oneof.DebianPackage = t
	case *debian.Debrebuild:
		oneof.Debrebuild = t
	case *debian.DebootsnapSbuild:
		oneof.DebootsnapSbuild = t
	case *rubygems.GemBuild:
		oneof.GemBuild = t
	case *oci.DockerfileBuild:
		oneof.DockerfileBuild = t
	case *rebuild.ManualStrategy:
		oneof.ManualStrategy = t
	case *rebuild.WorkflowStrategy:
		oneof.WorkflowStrategy = t
	}
	return oneof
}

// Strategy returns the strategy contained inside the oneof, or an error if the wrong number are present.
func (oneof *StrategyOneOf) Strategy() (rebuild.Strategy, error) {
	var num int
	var s rebuild.Strategy
	{
		if oneof.LocationHint != nil {
			num++
			s = oneof.LocationHint
		}
		if oneof.PureWheelBuild != nil {
			num++
			s = oneof.PureWheelBuild
		}
		if oneof.PlatformWheelBuild != nil {
			num++
			s = oneof.PlatformWheelBuild
		}
		if oneof.PyPISdistBuild != nil {
			num++
			s = oneof.PyPISdistBuild
		}
		if oneof.NPMPackBuild != nil {
			num++
			s = oneof.NPMPackBuild
		}
		if oneof.NPMCustomBuild != nil {
			num++
			s = oneof.NPMCustomBuild
		}
		if oneof.CratesIOCargoPackage != nil {
			num++
			s = oneof.CratesIOCargoPackage
		}
		if oneof.DebianPackage != nil {
			num++
			s = oneof.DebianPackage
		}
		if oneof.Debrebuild != nil {
			num++
			s = oneof.Debrebuild
		}
		if oneof.DebootsnapSbuild != nil {
			num++
			s = oneof.DebootsnapSbuild
		}
		if oneof.GemBuild != nil {
			num++
			s = oneof.GemBuild
		}
		if oneof.DockerfileBuild != nil {
			num++
			s = oneof.DockerfileBuild
		}
		if oneof.ManualStrategy != nil {
			num++
			s = oneof.ManualStrategy
		}
		if oneof.WorkflowStrategy != nil {
			num++
			s = oneof.WorkflowStrategy
		}
		if oneof.MavenBuild != nil {
			num++
			s = oneof.MavenBuild
		}
		if oneof.GradleBuild != nil {
			num++
			s = oneof.GradleBuild
		}
	}
	if num != 1 {
		return nil, errors.Errorf("serialized StrategyOneOf should have exactly one strategy, found: %d", num)
	}
	return s, nil
}

type BuildDefinition struct {
	*StrategyOneOf    `json:",inline,omitempty" yaml:",inline,omitempty"`
	CustomStabilizers []stabilize.CustomStabilizerEntry `json:"custom_stabilizers,omitempty" yaml:"custom_stabilizers,omitempty"`
}

type VersionRequest struct {
	Service string `form:","`
}

var _ api.Input = VersionRequest{}

func (VersionRequest) Validate() error { return nil }

type VersionResponse struct {
	Version string
}

// SmoketestRequest is a single request to the smoketest endpoint.
type SmoketestRequest struct {
	Ecosystem rebuild.Ecosystem `form:",required"`
	Package   string            `form:",required"`
	Versions  []string          `form:",required"`
	ID        string            `form:",required"`
	Strategy  *StrategyOneOf    `form:""`
}

var _ api.Input = SmoketestRequest{}

func (SmoketestRequest) Validate() error { return nil }

// ToInputs converts a SmoketestRequest into rebuild.Input objects.
func (req SmoketestRequest) ToInputs() ([]rebuild.Input, error) {
	var inputs []rebuild.Input
	for _, v := range req.Versions {
		inputs = append(inputs, rebuild.Input{
			Target: rebuild.Target{
				Ecosystem: req.Ecosystem,
				Package:   req.Package,
				Version:   v,
			},
		})
	}
	if req.Strategy != nil {
		if len(inputs) != 1 {
			return nil, errors.Errorf("strategy provided, expected exactly one version, got %d", len(req.Versions))
		}
		strategy, err := req.Strategy.Strategy()
		if err != nil {
			return nil, errors.Wrap(err, "parsing strategy in SmoketestRequest")
		}
		inputs[0].Strategy = strategy
	}
	return inputs, nil
}

type Verdict struct {
	Target        rebuild.Target
	Message       string
	StrategyOneof StrategyOneOf
	Provenance    *StrategyProvenance // strategy inputs, nil when unresolved or unrecorded by the producer
	Timings       rebuild.Timings     // members are individually nullable
}

// SmoketestResponse is the result of a rebuild smoketest.
type SmoketestResponse struct {
	Verdicts []Verdict
	Executor string
}

func validateDebianVersion(version string) error {
	if v, err := debreg.ParseVersion(version); err != nil {
		return errors.Wrap(err, "parsing version")
	} else if v.Epoch == "" {
		return errors.New("version must specify epoch prefix e.g. 1:")
	}
	return nil
}

// RebuildPackageRequest is a single request to the rebuild package endpoint.
type RebuildPackageRequest struct {
	Ecosystem         rebuild.Ecosystem `form:",required"`
	Package           string            `form:",required"`
	Version           string            `form:",required"`
	Artifact          string            `form:""`
	ID                string            `form:",required"`
	UseRepoDefinition bool              `form:""`
	UseSyscallMonitor bool              `form:""`
	UseNetworkProxy   bool              `form:""`
	BuildTimeout      time.Duration     `form:""` // Cancel the build after this amount of time.
	OverwriteMode     OverwriteMode     `form:""`
	ExecutionHint     ExecutionHint     `form:""`
	SizeHint          SizeHint          `form:""`
	AgentSessionID    string            `form:""`
	AgentIterationID  string            `form:""`
}

// ExecutionHint describes the preferred execution mode for a rebuild.
type ExecutionHint string

const (
	// UnspecifiedExecution is the zero value for ExecutionHint.
	UnspecifiedExecution ExecutionHint = ""
	// FastExecution hints that the build should be executed in-process if possible,
	// returning only when the operation is complete.
	FastExecution ExecutionHint = "FAST"
	// ExtendedExecution hints that the build is expected to take a long time
	// and should be executed asynchronously via a background job.
	ExtendedExecution ExecutionHint = "EXTENDED"
)

// SizeHint describes the amount of resources (disk, ram, cpu) a rebuild is expected to utilize.
type SizeHint = target.SizeHint

const (
	// UnspecifiedSize is the zero value for SizeHint.
	UnspecifiedSize = target.UnspecifiedSize
	// ShrimpSize hints that the build is expected to use minimal resources
	// and can be accommodated on smaller, standard workers.
	ShrimpSize = target.ShrimpSize
	// JumboSize hints that the build is resource-intensive and requires
	// allocation to larger, high-capacity workers.
	JumboSize = target.JumboSize
)

var _ api.Input = RebuildPackageRequest{}

func (r RebuildPackageRequest) Validate() error {
	switch r.OverwriteMode {
	case OverwriteServiceUpdate, OverwriteForce, OverwriteMode(""):
	default:
		return errors.Errorf("Unknown OverwriteMode: %s", r.OverwriteMode)
	}
	if r.Artifact == "" {
		return errors.New("artifact must not be empty")
	}
	if (r.AgentSessionID == "") != (r.AgentIterationID == "") {
		return errors.New("agent_session_id and agent_iteration_id must be set together")
	}
	if r.AgentSessionID != "" && r.UseRepoDefinition {
		return errors.New("agent promotion cannot be combined with use_repo_definition")
	}
	if r.Ecosystem == rebuild.Debian {
		if err := validateDebianVersion(r.Version); err != nil {
			return err
		}
	}
	return nil
}

// InferenceRequest is a single request to the inference endpoint.
type InferenceRequest struct {
	Ecosystem    rebuild.Ecosystem `form:",required"`
	Package      string            `form:",required"`
	Version      string            `form:",required"`
	Artifact     string            `form:""`
	StrategyHint *StrategyOneOf    `form:""`
}

var _ api.Input = InferenceRequest{}

func (req InferenceRequest) Validate() error {
	if req.StrategyHint == nil {
	} else if s, err := req.StrategyHint.Strategy(); err != nil {
		return err
	} else if _, ok := s.(*rebuild.LocationHint); !ok {
		return errors.Errorf("strategy hint should be a LocationHint, got: %T", s)
	}
	if req.Artifact == "" {
		return errors.New("artifact must not be empty")
	}
	if req.Ecosystem == rebuild.Debian {
		if err := validateDebianVersion(req.Version); err != nil {
			return err
		}
	}
	return nil
}

func (req InferenceRequest) LocationHint() *rebuild.LocationHint {
	if req.StrategyHint == nil {
		return nil
	}
	s, _ := req.StrategyHint.Strategy()
	return s.(*rebuild.LocationHint)
}

type CreateRunRequest struct {
	BenchmarkName string `form:","`
	BenchmarkHash string `form:","`
	Type          string `form:","`
}

var _ api.Input = CreateRunRequest{}

// Validate parses the CreateRun form values into a CreateRunRequest.
func (req CreateRunRequest) Validate() error {
	if _, err := hex.DecodeString(req.BenchmarkHash); err != nil {
		return errors.Wrap(err, "decoding hex hash")
	}
	return nil
}

// RebuildStatus is the status of a rebuild attempt.
type RebuildStatus string

const (
	RebuildStatusUnspecified RebuildStatus = "" // zero value; old records
	RebuildStatusRunning     RebuildStatus = "RUNNING"
	RebuildStatusSuccess     RebuildStatus = "SUCCESS"
	RebuildStatusFailure     RebuildStatus = "FAILURE" // ran, verification didn't match
	RebuildStatusError       RebuildStatus = "ERROR"   // infra/internal error
	RebuildStatusCancelled   RebuildStatus = "CANCELLED"
)

// RebuildAttempt stores rebuild and execution metadata on a single smoketest run.
type RebuildAttempt struct {
	Ecosystem       string                `firestore:"ecosystem,omitempty"`
	Package         string                `firestore:"package,omitempty"`
	Version         string                `firestore:"version,omitempty"`
	Artifact        string                `firestore:"artifact,omitempty"`
	Status          RebuildStatus         `firestore:"status,omitempty"`
	Success         bool                  `firestore:"success,omitempty"`
	Message         string                `firestore:"message,omitempty"`
	Strategy        StrategyOneOf         `firestore:"strategyoneof,omitempty"`
	Dockerfile      string                `firestore:"dockerfile,omitempty"`
	BuildTimings    *rebuild.BuildTimings `firestore:"timings,omitempty"` // stored under the legacy "timings" key
	ExecutorVersion string                `firestore:"executor_version,omitempty"`
	RunID           string                `firestore:"run_id,omitempty"`
	BuildID         string                `firestore:"build_id,omitempty"`
	ObliviousID     string                `firestore:"oblivious_id,omitempty"`
	Provenance      *StrategyProvenance   `firestore:"provenance,omitempty"` // strategy inputs, nil for legacy records or pre-resolution failures
	Costs           *AttemptCosts         `firestore:"costs,omitempty"`      // measured resource costs
	Started         time.Time             `firestore:"started,omitempty"`    // The time rebuild started
	Finished        time.Time             `firestore:"finished,omitempty"`   // The time rebuild finished
	Created         time.Time             `firestore:"created,omitempty"`    // The time this record was created
	Updated         time.Time             `firestore:"updated,omitempty"`    // The time this record was last written
}

func (a RebuildAttempt) Target() rebuild.Target {
	return rebuild.Target{
		Ecosystem: rebuild.Ecosystem(a.Ecosystem),
		Package:   a.Package,
		Version:   a.Version,
		Artifact:  a.Artifact,
	}
}

// Timings reassembles the rebuild's aggregate durations from the stored parts.
func (a RebuildAttempt) Timings() rebuild.Timings {
	t := rebuild.Timings{Build: a.BuildTimings}
	if a.Costs != nil && a.Costs.InferenceSeconds > 0 {
		t.Infer = new(time.Duration(a.Costs.InferenceSeconds * float64(time.Second)))
	}
	return t
}

// PolicyStatus is the outcome of a server-side policy evaluation.
type PolicyStatus string

const (
	PolicyStatusApproved PolicyStatus = "APPROVED"
	PolicyStatusHeld     PolicyStatus = "HELD"
)

// PolicyResult records the server-side policy evaluation of a build,
// covering strategy and network log checks.
type PolicyResult struct {
	Status    PolicyStatus `json:"status,omitempty" firestore:"status,omitempty"`
	Reasons   []string     `json:"reasons,omitempty" firestore:"reasons,omitempty"`
	Evaluated time.Time    `json:"evaluated,omitzero" firestore:"evaluated,omitempty"`
}

// Run stores metadata on an execution grouping.
type Run struct {
	ID            string    `firestore:"id,omitempty"`
	BenchmarkName string    `firestore:"benchmark_name,omitempty"`
	BenchmarkHash string    `firestore:"benchmark_hash,omitempty"`
	Type          string    `firestore:"run_type,omitempty"`
	Created       time.Time `firestore:"created,omitempty"`
}

type TargetEvent struct {
	Ecosystem rebuild.Ecosystem `form:",required"`
	Package   string            `form:",required"`
	Version   string            `form:",required"`
	Artifact  string            `form:""`
}

func (TargetEvent) Validate() error { return nil }

func (e TargetEvent) From(t rebuild.Target) TargetEvent {
	e.Ecosystem = t.Ecosystem
	e.Package = t.Package
	e.Version = t.Version
	e.Artifact = t.Artifact
	return e
}

var _ api.Input = TargetEvent{}

// AnalyzeRebuildRequest is a request to analyze a rebuilt package.
type AnalyzeRebuildRequest struct {
	Ecosystem rebuild.Ecosystem `form:",required"`
	Package   string            `form:",required"`
	Version   string            `form:",required"`
	Artifact  string            `form:",required"`
	Extras    string            `form:""`
	Timeout   time.Duration     `form:""`
}

var _ api.Input = AnalyzeRebuildRequest{}

func (req AnalyzeRebuildRequest) Validate() error { return nil }

// Execution mode describes the manner in which a rebuild happens.
type ExecutionMode string

const (
	SmoketestMode ExecutionMode = "smoketest" // No attestations, faster.
	AttestMode    ExecutionMode = "attest"    // Creates attestations, slower.
	AgentMode     ExecutionMode = "agent"     // Agent service for debugging.
)

// OverwriteMode defines the justification for overwriting an existing attestation.
type OverwriteMode string

const (
	// OverwriteServiceUpdate indicates a rebuild is justified by a change in the service environment/dependencies.
	OverwriteServiceUpdate OverwriteMode = "SERVICE_UPDATE"
	// OverwriteForce indicates a manual, forced rebuild (e.g. for key rotation or other administrative actions).
	OverwriteForce OverwriteMode = "FORCE"
)

// Agent-related constants and types for AI agent feature

// Agent session status constants
const (
	AgentSessionStatusInitializing = "INITIALIZING"
	AgentSessionStatusRunning      = "RUNNING"
	AgentSessionStatusCompleted    = "COMPLETED"
)

// AgentExecutionMode selects where an agent session's iteration builds execute.
type AgentExecutionMode string

const (
	// AgentExecutionModeGCB executes each iteration's build on Cloud Build
	// inside the agent API's iteration handler (the default).
	AgentExecutionModeGCB AgentExecutionMode = "gcb"
	// AgentExecutionModeScratch iterates builds on a per-session scratch
	// VM, driven by the agent through the scratch exec API. The scratch is
	// allocated by the session creator and handed to the agent. Iterative
	// attempts are executed on scratch while final verification attempts are
	// still routed to GCB.
	// NOTE: Since only verification attempts go through the API-mediated GCB
	// execution, only these will appear in the Session's Iterations.
	AgentExecutionModeScratch AgentExecutionMode = "scratch"
)

// Agent iteration status constants
const (
	AgentIterationStatusPending  = "PENDING"
	AgentIterationStatusBuilding = "BUILDING"
	AgentIterationStatusSuccess  = "SUCCESS"
	AgentIterationStatusFailed   = "FAILED"
	AgentIterationStatusError    = "ERROR"
)

// AgentCreateRequest creates a new agent session
type AgentCreateRequest struct {
	Target                 rebuild.Target     `form:",required"`
	RunID                  string             `form:""`
	MaxIterations          int                `form:""`
	IterationBudgetSeconds int                `form:""` // iteration start cutoff, 0 for none
	Context                *AgentContext      `form:""`
	ExecutionMode          AgentExecutionMode `form:""` // Empty means AgentExecutionModeGCB
	ExternalAgent          bool               `form:""` // Skip the hosted agent job launch: the caller runs the agent binary
	Model                  string             `form:""` // Gemini model id for the session. Empty selects the agent's default.
	MachineClass           MachineClass       `form:""` // session size, empty for standard
}

var _ api.Input = AgentCreateRequest{}

func (r AgentCreateRequest) Validate() error {
	if r.Target.Ecosystem == "" || r.Target.Package == "" || r.Target.Version == "" || r.Target.Artifact == "" {
		return errors.New("target must be fully specified")
	}
	if r.IterationBudgetSeconds < 0 {
		return errors.New("iteration_budget_seconds must not be negative")
	}
	switch r.ExecutionMode {
	case "", AgentExecutionModeGCB, AgentExecutionModeScratch:
	default:
		return errors.Errorf("invalid execution_mode %q", r.ExecutionMode)
	}
	switch r.MachineClass {
	case "", MachineClassStandard, MachineClassJumbo:
	default:
		return errors.Errorf("invalid machine_class %q", r.MachineClass)
	}
	return nil
}

// AgentContext provides context for agent execution
type AgentContext struct {
	PriorSessions []string   `json:"prior_sessions,omitempty"`
	Seed          *AgentSeed `json:"seed,omitempty"`
}

// AgentSeed is the confirmed build of a session that reproduced another
// version of the same package, offered to a session as a starting point.
type AgentSeed struct {
	Version  string         `json:"version"`
	Session  string         `json:"session"`
	Strategy *StrategyOneOf `json:"strategy,omitempty"`
}

// AgentToolCall records one diagnosis tool call, written best effort to the
// sessions bucket beside the transcript. The transcript keeps only a
// truncated result, so this is what ties a call to the exec that ran it and
// to its full output when a session is debugged after it ends.
type AgentToolCall struct {
	SessionID string `json:"session_id"`
	Iteration int    `json:"iteration"` // messages/<n> transcript folder
	Seq       int    `json:"seq"`       // tool run order within Iteration
	Tool      string `json:"tool"`
	Command   string `json:"command,omitempty"`
	ExecID    string `json:"exec_id,omitempty"` // scratch exec op, if one ran
	OutURI    string `json:"out_uri,omitempty"` // full output: exec object or GCB log
	ExitCode  int    `json:"exit_code"`
	Error     string `json:"error,omitempty"`
	// Output sizes: in full, as shown to the model, and the cut between them.
	TotalBytes   int64     `json:"total_bytes"`
	SeenBytes    int       `json:"seen_bytes"`
	OmittedBytes int       `json:"omitted_bytes"`
	StartedAt    time.Time `json:"started_at,omitzero"`
	FinishedAt   time.Time `json:"finished_at,omitzero"`
}

// AgentCreateResponse returns the session ID and job name
type AgentCreateResponse struct {
	SessionID     string `json:"session_id"`
	ExeuctionName string `json:"execution_name"`
	ScratchID     string `json:"scratch_id,omitempty"` // Scratch-mode VM handle, passed by external-agent callers as --scratch-id
}

// AgentCreateIterationRequest records an iteration and triggers its GCB
// build. The server numbers the iteration from the session's IterationCount.
// Scratch-mode sessions submit only their confirmation builds here.
// Local attempts are tracked by the scratch exec ledger alone.
type AgentCreateIterationRequest struct {
	SessionID           string         `form:",required"`
	Strategy            *StrategyOneOf `form:",required"`
	Usage               *TokenUsage    `form:""` // LLM tokens consumed producing this iteration
	BuildTimeoutSeconds int            `form:""` // clamped by the service, 0 for the max
	AgentVersion        string         `form:""` // agent-reported build version, empty when unstamped
}

// AgentBuildTimeoutMax bounds an iteration's build. The service blocks on it
// within one request, and a session has an hour.
const AgentBuildTimeoutMax = 50 * time.Minute

var _ api.Input = AgentCreateIterationRequest{}

func (r AgentCreateIterationRequest) Validate() error {
	if r.BuildTimeoutSeconds < 0 {
		return errors.New("build timeout must not be negative")
	}
	return nil
}

// AgentCreateIterationResponse returns iteration and build IDs
type AgentCreateIterationResponse struct {
	IterationID string          `json:"iteration_id"`
	ObliviousID string          `json:"oblivious_id"`
	Iteration   *AgentIteration `json:"iteration"`
}

// AgentBuildResult contains build result with success status and optional error
type AgentBuildResult struct {
	BuildSuccess bool   `json:"build_success"`
	ErrorMessage string `json:"error_message,omitempty"`
}

// Agent session complete reasons
const (
	AgentCompleteReasonSuccess   = "SUCCESS"
	AgentCompleteReasonFailed    = "FAILED"
	AgentCompleteReasonError     = "ERROR"
	AgentCompleteReasonThrottled = "THROTTLED"
	AgentCompleteReasonGaveUp    = "GAVE_UP" // judged unbuildable at the ref
)

// AgentWonBy values indicate what proposed the strategy that a successful session built.
const (
	AgentWonByInference = "inference" // the first proposal, from inference with or without an LLM's repo hint
	AgentWonBySeed      = "seed"      // a sibling version's winning strategy
	AgentWonByAgent     = "agent"     // the LLM's own proposal or handoff
)

// AgentCandidate is a candidate artifact a session compared with upstream.
type AgentCandidate struct {
	Path    string `json:"path" firestore:"path,omitempty"`
	Entries int    `json:"entries" firestore:"entries,omitempty"` // differing summary entries, 0 if only bytes differ
}

// AgentCompleteRequest finalizes session with results
type AgentCompleteRequest struct {
	SessionID          string          `form:",required"`
	StopReason         string          `form:",required"`
	SuccessIterationID string          `form:""`
	WonBy              string          `form:""` // on success, an AgentWonBy value
	Summary            string          `form:""`
	Closest            *AgentCandidate `form:""` // on give-up, the closest candidate the job compared
	Usage              *TokenUsage     `form:""` // total LLM tokens consumed across the session
}

var _ api.Input = AgentCompleteRequest{}

func (AgentCompleteRequest) Validate() error { return nil }

// AgentCompleteResponse is returned when completing an agent session
type AgentCompleteResponse struct {
	Success bool `json:"success"`
}

// AgentSession stores agent session metadata in Firestore
type AgentSession struct {
	ID                     string             `firestore:"id,omitempty"`
	RunID                  string             `firestore:"run_id,omitempty"`
	Target                 rebuild.Target     `firestore:"target,omitempty"`
	MaxIterations          int                `firestore:"max_iterations,omitempty"`
	IterationCount         int                `firestore:"iteration_count,omitempty"` // Iterations recorded so far. New iterations are numbered from it.
	TimeoutSeconds         int                `firestore:"timeout_seconds,omitempty"`
	IterationBudgetSeconds int                `firestore:"iteration_budget_seconds,omitempty"` // Iteration start cutoff. 0 for none.
	Context                *AgentContext      `firestore:"context,omitempty"`
	Status                 string             `firestore:"status,omitempty"`
	ExecutionName          string             `firestore:"execution_name,omitempty"`
	ExecutionMode          AgentExecutionMode `firestore:"execution_mode,omitempty"` // Empty means GCB (sessions predating scratch support)
	Model                  string             `firestore:"model,omitempty"`          // Gemini model id driving the session
	ScratchID              string             `firestore:"scratch_id,omitempty"`     // Scratch VM bound to the session (scratch execution mode only)
	Usage                  *TokenUsage        `firestore:"usage,omitempty"`          // total LLM tokens, reported at completion
	Created                time.Time          `firestore:"created,omitempty"`
	Updated                time.Time          `firestore:"updated,omitempty"`
	StopReason             string             `firestore:"stop_reason,omitempty"`
	SuccessIteration       string             `firestore:"success_iteration,omitempty"`
	WonBy                  string             `firestore:"won_by,omitempty"` // on success, an AgentWonBy value
	Summary                string             `firestore:"summary,omitempty"`
	Closest                *AgentCandidate    `firestore:"closest,omitempty"` // on give-up, the closest candidate the job compared
}

// AgentIteration stores iteration metadata in Firestore
type AgentIteration struct {
	ID           string            `firestore:"id,omitempty"`
	SessionID    string            `firestore:"session_id,omitempty"`
	Number       int               `firestore:"number,omitempty"`
	Strategy     *StrategyOneOf    `firestore:"strategy,omitempty"`
	ObliviousID  string            `firestore:"build_id,omitempty"`
	Status       string            `firestore:"status,omitempty"`
	Result       *AgentBuildResult `firestore:"result,omitempty"`
	PolicyResult *PolicyResult     `firestore:"policy_result,omitempty"`
	Usage        *TokenUsage       `firestore:"usage,omitempty"`         // LLM tokens attributed to this iteration
	AgentVersion string            `firestore:"agent_version,omitempty"` // agent-reported build version, possibly empty
	Created      time.Time         `firestore:"created,omitempty"`
	Updated      time.Time         `firestore:"updated,omitempty"`
}

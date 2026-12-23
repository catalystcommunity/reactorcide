package worker

import (
	"context"
	"io"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/jobtelemetry"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/resources"
)

// JobRunner defines the interface for container runtime backends This
// abstraction allows the worker to spawn job containers using different
// runtimes (Docker, containerd, Kubernetes) without changing the core worker
// logic.
type JobRunner interface {
	// SpawnJob creates and starts a job container with the specified
	// configuration Returns a unique job ID/handle and any error encountered
	SpawnJob(ctx context.Context, config *JobConfig) (string, error)

	// StreamLogs streams stdout/stderr from a running job container Returns
	// separate readers for stdout and stderr
	StreamLogs(ctx context.Context, jobID string) (stdout io.ReadCloser, stderr io.ReadCloser, err error)

	// WaitForCompletion blocks until the job container exits Returns the exit
	// code and any error encountered
	WaitForCompletion(ctx context.Context, jobID string) (int, error)

	// Stop requests a graceful shutdown of a running job: SIGTERM to the
	// container's PID 1 (giving runnerlib's SIGTERM trap a chance to run
	// PluginPhase.CLEANUP/ON_ERROR and cleanup_vcs_auth), then a forced kill
	// if the container/pod hasn't exited within grace. Stop does not remove
	// the container/pod — callers still call Cleanup afterward
	// (WaitForCompletion unblocking is what tells the caller it's safe to do
	// so).
	//
	// grace == 0 requests immediate forced termination (no SIGTERM wait) —
	// used by the admin "kill" path when it needs an unambiguous immediate
	// stop rather than going through Cleanup directly (e.g. to unblock a
	// stuck WaitForCompletion caller). Cleanup remains the primary "kill"
	// primitive at the caller layer — Stop(grace=0) exists so runner backends
	// have a single, testable primitive for "terminate now".
	//
	// Calling Stop on a container/pod that has already exited or been removed
	// must be a safe no-op (implementations should tolerate "not found" style
	// errors rather than returning them as failures), since the worker's
	// cancel-poll and the container's own natural completion can race.
	Stop(ctx context.Context, jobID string, grace time.Duration) error

	// Cleanup removes the job container and associated resources Should be
	// called after the job completes (success or failure)
	Cleanup(ctx context.Context, jobID string) error

	// SampleResources returns one resource snapshot for a running job. A
	// backend omits unavailable values and returns safe availability reasons.
	SampleResources(ctx context.Context, jobID string, options ResourceSampleOptions) (ResourceSnapshot, error)
}

// WorkflowOutputReader is an optional runner capability for backends whose
// job workspace is not mounted on the worker host. The coordinator worker
// calls TakeWorkflowOutput after WaitForCompletion and before Cleanup.
// Implementations must not log the returned document.
type WorkflowOutputReader interface {
	TakeWorkflowOutput(jobID string) (string, bool)
}

// ExecutionTimingReader returns timestamps from the runtime's main container.
// Zero values mean that the container has not reached that state.
type ExecutionTimingReader interface {
	ExecutionTiming(ctx context.Context, jobID string) (ExecutionTiming, error)
}

type ExecutionTiming struct {
	StartedAt  time.Time
	FinishedAt time.Time
	// MainNotStarted is true when the runtime shows the job, and shows
	// that its main container never started (for example, a pending pod
	// whose main container is waiting). A zero StartedAt alone is not
	// proof: the runtime can have lost the job.
	MainNotStarted bool
}

// ResourceSampleOptions selects the resource groups for one snapshot.
type ResourceSampleOptions struct {
	IncludeStorage bool
}

// ResourceSnapshot is one backend-neutral set of metrics at ObservedAt.
type ResourceSnapshot struct {
	ObservedAt  time.Time
	Series      []jobtelemetry.SeriesDefinition
	Values      []jobtelemetry.Value
	Unavailable []jobtelemetry.Unavailable
}

// VMImageCacheManager is an optional capability implemented by an OCI-backed
// VM runner. The coordinator-mediated worker uses it for startup prefetch and
// periodic retention without coupling other runners to VM images.
type VMImageCacheManager interface {
	PrefetchImages(ctx context.Context, imageRefs []string) error
	PruneImages(ctx context.Context, maxUnused time.Duration, now time.Time) (int, error)
}

// Capability constants for job requirements
const (
	// CapabilityDocker provides access to a docker CLI for running ad-hoc
	// containers (e.g. integration tests). Implementations historically
	// privilege the job container and expose a runtime socket. Prefer
	// CapabilityBuilder for building images — that leaves the job container
	// unprivileged.
	CapabilityDocker = "docker"

	// CapabilityBuilder provisions a buildkitd sidecar and injects
	// BUILDKIT_HOST=tcp://localhost:1234 into the job, so jobs can build and
	// push container images without privileged access or host runtime
	// coupling. The sidecar's registry policy (insecure registries, CA
	// bundles, etc.) comes from operator-provided buildkitd.toml, not from
	// the job.
	CapabilityBuilder = "builder"

	// CapabilityGPU provides access to GPU resources. NOT YET IMPLEMENTED -
	// placeholder for future development. DockerRunner: would use --gpus all
	// flag KubernetesRunner: would add nvidia.com/gpu resource request
	CapabilityGPU = "gpu"
)

// BuilderSidecarPort is the TCP port buildkitd listens on inside its sidecar
// container. Jobs reach it via BUILDKIT_HOST=tcp://localhost:1234 when they
// share netns with the sidecar.
const BuilderSidecarPort = 1234

// BuilderHostEnv is the env var set on the job container when
// CapabilityBuilder is present, pointing buildctl at the sidecar.
const BuilderHostEnv = "BUILDKIT_HOST"

// DefaultBuilderImage is the buildkitd image used for builder sidecars when
// REACTORCIDE_BUILDER_IMAGE is not set.
const DefaultBuilderImage = "moby/buildkit:v0.17.3"

// HasCapability returns true if caps contains the given capability.
func HasCapability(caps []string, want string) bool {
	for _, c := range caps {
		if c == want {
			return true
		}
	}
	return false
}

// JobConfig contains all the configuration needed to spawn a job container.
// The container's entrypoint is always cleared - the Command field contains
// the full command to execute. Users can run their own commands or invoke
// runnerlib for source preparation and lifecycle hooks.
type JobConfig struct {
	// Container image to use (e.g., "reactorcide/runner:latest")
	Image string

	// Command to execute in the container. The container's entrypoint is
	// cleared, so this is the full command (e.g., ["sh", "-c", "make build"])
	Command []string

	// Arch is the arch characteristic that the job named, or empty. A
	// Kubernetes worker with additional architectures selects the node by it
	// (KubernetesRunner.SetDefaultArch); other runners ignore it.
	Arch string

	// Environment variables to inject into the container
	Env map[string]string

	// WorkspaceDir is the host directory to mount into the container at /job
	WorkspaceDir string

	// SourceDir is an optional host directory to mount at /job/src in the
	// container. Used by run-local to mount user's source into the standard
	// production layout.
	SourceDir string

	// SourceMountPath is the container path where SourceDir is mounted.
	// Defaults to /job/src when empty.
	SourceMountPath string

	// WorkingDir is the working directory inside the container (default:
	// /job)
	WorkingDir string

	// Capabilities declares what the job needs from the runtime environment.
	// Each runner interprets these appropriately for its environment. See
	// CapabilityDocker, CapabilityGPU constants.
	Capabilities []string

	// ImagePullSecrets lists names of Kubernetes Secrets the job requested
	// for pulling its image. Names only, never values. KubernetesRunner
	// enforces its allowlist and adds approved names to the pod spec's
	// imagePullSecrets; other runners preserve the field and never read a
	// Kubernetes Secret.
	ImagePullSecrets []string

	// RunAsUser optionally overrides the container user ("uid:gid"). When
	// empty, runners default to RunnerUser. Capabilities provision runtime
	// services/privileges but do not implicitly change the job user.
	// run-local sets this to the host uid so bind-mounted sources are
	// writable.
	RunAsUser string

	// RunAsAdministrator applies only to Windows VM guests. The in-guest
	// daemon uses it only when it must create the job account because the
	// image has no such account: it says whether the new account goes in
	// Administrators. nil means administrator (true). An account that the
	// image already has is not changed. Container runners ignore it.
	RunAsAdministrator *bool

	// ExtraMounts are additional bind mounts in "hostpath:containerpath[:ro]"
	// format. Used by run-local to inject a synthetic /etc/passwd and
	// /etc/group for the host uid so tools like ssh find a valid user entry.
	ExtraMounts []string

	// JobFiles are small files that the worker gives the job under /job
	// (name -> content), for example quarantined-tests.json (WP15).
	// Docker and containerd read them from WorkspaceDir, where the worker
	// writes them; Kubernetes writes them in the prepare-workspace init
	// container. A name has only [A-Za-z0-9._-] characters.
	JobFiles map[string][]byte

	// VCSAuth contains per-job checkout credential files. Docker/containerd
	// jobs read these from WorkspaceDir; Kubernetes jobs materialize them as
	// a short-lived Secret copied into an emptyDir.
	VCSAuth *VCSAuthConfig

	// Timeout for the job execution (0 = no timeout)
	TimeoutSeconds int

	// Resource requests/limits. Values are Kubernetes-style quantity strings
	// (https://kubernetes.io/docs/reference/kubernetes-api/common-definitions/quantity/,
	// validated by k8s.io/apimachinery/pkg/api/resource -- see
	// internal/resources.ParseResources): "1", "2", "500m" for CPU; "4Gi",
	// "512Mi" for memory. Memory is limit-only -- there is no MemoryRequest,
	// mirroring the Job model and DB schema (memory is a pure ceiling, not a
	// reservation). CPURequest is advisory for runners that have no native
	// CPU reservation concept (see DockerRunner: mapped to --cpu-shares);
	// KubernetesRunner sets it as a real requests.cpu.
	CPURequest string // e.g., "1" or "500m"; advisory outside Kubernetes
	CPULimit   string // e.g., "1", "2", or "500m"
	// StorageRequest/StorageLimit are the ephemeral (scratch) storage of the
	// job container, in the memory grammar ("10Gi"). Kubernetes sets them as
	// ephemeral-storage; Docker and containerd do not enforce them.
	StorageRequest string
	StorageLimit   string
	MemoryLimit    string // e.g., "512Mi" or "4Gi"
	// MemoryScratch are the scratch directories to put in memory. Only a
	// MemoryScratchRunner gets them; see PrepareMemoryScratch.
	MemoryScratch []resources.MemoryScratch

	// Job metadata (for labeling/tagging)
	JobID     string
	QueueName string

	// Egress, when set, sends all egress of the job through the egress
	// proxy (see egress.go and docs/egress-proxy.md). nil keeps the
	// network of the runner as it is.
	Egress *EgressConfig

	// Cache is the cache decision of the coordinator (Lease.cache): the
	// namespace and the write mode of the builder cache (builder_cache.go).
	// nil keeps the shared cache volume with writes.
	Cache *CacheConfig
}

// VCSAuthConfig contains runtime Git auth material for source preparation.
// Secret values must not be logged or exposed as environment values.
type VCSAuthConfig struct {
	ContainerDir string
	GitConfig    string
	Credentials  string
	SecretValues []string
}

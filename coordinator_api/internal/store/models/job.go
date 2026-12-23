package models

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/characteristics"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/resources"
	"github.com/lib/pq"
	"gorm.io/gorm"
)

// JSONB represents a JSON field that can be stored in PostgreSQL JSONB column
type JSONB map[string]interface{}

// Value implements driver.Valuer interface for database storage
func (j JSONB) Value() (driver.Value, error) {
	if j == nil {
		return nil, nil
	}
	return json.Marshal(j)
}

// Scan implements sql.Scanner interface for database retrieval
func (j *JSONB) Scan(value interface{}) error {
	if value == nil {
		*j = nil
		return nil
	}

	var bytes []byte
	switch v := value.(type) {
	case []byte:
		bytes = v
	case string:
		bytes = []byte(v)
	default:
		return fmt.Errorf("cannot scan %T into JSONB", value)
	}

	return json.Unmarshal(bytes, j)
}

// Job represents a job submission in the coordinator API
type Job struct {
	JobID     string    `gorm:"primaryKey;type:uuid;default:generate_ulid()" json:"job_id"`
	CreatedAt time.Time `gorm:"autoCreateTime:false;default:timezone('utc', now())" json:"created_at"`
	UpdatedAt time.Time `gorm:"autoUpdateTime:false;default:timezone('utc', now())" json:"updated_at"`
	UserID    string    `gorm:"type:uuid;default:null" json:"user_id,omitempty"`
	OrgID     string    `gorm:"column:org_id;type:uuid;not null" json:"-"`
	ProjectID *string   `gorm:"type:uuid" json:"project_id"`

	// Job metadata
	Name        string `gorm:"type:text;not null" json:"name"`
	Description string `gorm:"type:text" json:"description"`
	JobFile     string `gorm:"type:text" json:"job_file,omitempty"`

	// Source configuration (untrusted code being tested - optional)
	// VCS-agnostic fields: works with git, mercurial, svn, or any source control
	SourceURL  *string     `gorm:"type:text" json:"source_url"`
	SourceRef  *string     `gorm:"type:text" json:"source_ref"`
	SourceType *SourceType `gorm:"type:source_type" json:"source_type"`
	SourcePath *string     `gorm:"type:text" json:"source_path"`

	// CI Source configuration (trusted CI pipeline code - optional)
	CISourceType *SourceType `gorm:"type:source_type" json:"ci_source_type"`
	CISourceURL  *string     `gorm:"type:text" json:"ci_source_url"`
	CISourceRef  *string     `gorm:"type:text" json:"ci_source_ref"`

	// Container configuration
	ContainerImage *string `gorm:"type:text" json:"container_image"` // Custom image per job
	// ImageAlias is the image alias name that the job named (migration
	// 000068). The pinned reference of the alias at job creation is in the
	// image field of the job (ContainerImage when set, else RunnerImage).
	// nil when the job named a reference.
	ImageAlias *string `gorm:"column:image_alias;type:text" json:"image_alias,omitempty"`
	// ImagePinAlias is the name of the alias that pinned the digest of a
	// job that named a pinned reference directly (migration 000072). A
	// retry or a rerun of the job resolves through this alias and uses its
	// current pin. nil when the job named an alias (see ImageAlias), or
	// for a job with no image_digest.
	ImagePinAlias *string `gorm:"column:image_pin_alias;type:text" json:"image_pin_alias,omitempty"`
	// ImageRetryOf is the image of the earlier run in display form
	// ("alias (ref)" or "ref"), when a retry or a rerun got another image
	// than the earlier run because the alias has a new pin (migration
	// 000072). nil when the image did not change.
	ImageRetryOf *string `gorm:"column:image_retry_of;type:text" json:"image_retry_of,omitempty"`

	// Runnerlib configuration
	CodeDir     string `gorm:"type:text;not null;default:'/job/src'" json:"code_dir"`
	JobDir      string `gorm:"type:text;not null;default:'/job/src'" json:"job_dir"`
	JobCommand  string `gorm:"type:text;not null" json:"job_command"`
	RunnerImage string `gorm:"type:text;not null;default:'containers.catalystsquad.com/public/reactorcide/runnerbase:dev'" json:"runner_image"`
	JobEnvVars  JSONB  `gorm:"type:jsonb" json:"job_env_vars"`
	JobEnvFile  string `gorm:"type:text" json:"job_env_file"`

	// Job execution settings
	TimeoutSeconds int `gorm:"default:3600" json:"timeout_seconds"`
	Priority       int `gorm:"default:0" json:"priority"`
	// PriorityLane and PriorityReason tell how the coordinator computed
	// Priority (internal/priority, docs/priority.md). Empty for a job made
	// before lanes.
	PriorityLane   string          `gorm:"column:priority_lane;type:text;not null;default:''" json:"priority_lane,omitempty"`
	PriorityReason *DecisionReason `gorm:"column:priority_reason;type:jsonb;serializer:json" json:"priority_reason,omitempty"`
	Capabilities   pq.StringArray  `gorm:"type:text[]" json:"capabilities"`
	// ImagePullSecrets holds Kubernetes Secret NAMES the job may use to pull
	// its image — never credentials. The worker enforces its allowlist
	// before Kubernetes Job creation.
	ImagePullSecrets pq.StringArray `gorm:"type:text[]" json:"image_pull_secrets"`
	RunAsUser        string         `gorm:"type:text" json:"run_as_user"`
	// RunAsAdministrator is the job's run_as.administrator value. It applies
	// only to Windows VM jobs whose guest daemon must create the job
	// account. nil means not set (the guest default, administrator).
	RunAsAdministrator *bool `gorm:"column:run_as_administrator" json:"run_as_administrator,omitempty"`

	// Queue integration
	//
	// QueueName holds the resolved queue's QueueUUID (see models.Queue) --
	// the literal Corndogs queue string a job's task is submitted to. It is
	// set by the submit path (FindOrCreateQueueByCharacteristics) from
	// Characteristics below, immediately before the Corndogs submit call;
	// the "reactorcide-jobs" default here is a pre-queue-routing legacy
	// value that submit paths always overwrite.
	QueueName       string `gorm:"type:text;not null;default:'reactorcide-jobs'" json:"queue_name"`
	WorkerClass     string `gorm:"type:text;not null;default:'default'" json:"worker_class"`
	AutoTargetState string `gorm:"type:text;default:'running'" json:"auto_target_state"`

	// Characteristics is this job's characteristic set, used to
	// find-or-create the queue QueueName resolves to. Parsed from a job
	// spec's `characteristics` block via
	// internal/characteristics.ParseJobCharacteristics, which injects
	// "os":"linux" when the spec omits "os" -- so this is never meaningfully
	// empty once a job has gone through the submit path, even though the NOT
	// NULL DEFAULT on the column itself is '{}' (see
	// coredb/migrations/000020_queues.sql for why the default lives in Go,
	// not SQL). Uses characteristics.Characteristics' own type-preserving
	// JSON encoding via GORM's json serializer (see models/queue.go).
	Characteristics characteristics.Characteristics `gorm:"column:characteristics;type:jsonb;serializer:json;not null" json:"characteristics"`

	// Current state
	//
	// "cancelling" is a transient state: it means a graceful cancel has been
	// requested (via CancelJob/CancelWorkflow) but the worker has not yet
	// confirmed the job container has stopped. The worker's heartbeat/
	// supervision loop observes this state and drives the job to its terminal
	// "cancelled" status. Requires the "cancelling" value to also be present
	// in the jobs.status CHECK constraint (owned by the schema/migration
	// wave, see coredb/migrations) — this Go-level enum is documentation-only
	// since models are hand-matched to SQL rather than AutoMigrated.
	Status         string  `gorm:"type:text;not null;default:'submitted';check:status IN ('submitted', 'queued', 'scheduling', 'running', 'cancelling', 'completed', 'failed', 'cancelled', 'timeout')" json:"status"`
	CorndogsTaskID *string `gorm:"type:uuid" json:"corndogs_task_id"`

	// CancelMode records which kind of cancel request drove the job into
	// "cancelling": "cancel" (graceful — SIGTERM, runnerlib cleanup hooks,
	// forced kill only after the configured grace) or "kill" (immediate
	// forced Cleanup, no grace). Empty/NULL outside the "cancelling" status
	// (and briefly during "cancelled" finalization). See CanBeKilled and
	// IsKillRequested, and internal/jobcontrol.transitionJob, which is the
	// only writer. Requires "cancel_mode" to also exist as a column with a
	// CHECK constraint (coredb/migrations/000019_job_cancel_mode.sql) —
	// this Go-level enum is documentation-only, same caveat as Status above.
	CancelMode string `gorm:"type:text;check:cancel_mode IN ('cancel', 'kill')" json:"cancel_mode,omitempty"`

	// Execution metadata
	SchedulingStartedAt *time.Time `json:"scheduling_started_at"`
	StartedAt           *time.Time `json:"started_at"`
	CompletedAt         *time.Time `json:"completed_at"`
	ExitCode            *int       `json:"exit_code"`
	WorkerID            *string    `gorm:"type:text" json:"worker_id"`
	Notes               string     `gorm:"type:text" json:"notes"`
	RetryCount          int        `gorm:"default:0" json:"retry_count"`
	LastError           string     `gorm:"type:text" json:"last_error"`
	// FailureClass is the structured cause of a terminal job that did not
	// complete: one of FailureClasses (see failure_class.go). NULL for a
	// job that is not terminal, completed, or (for rows older than
	// migration 000047) has an unknown cause. FailureDetail is a short
	// reason for the class, for example "OOMKilled" or "ErrImagePull".
	FailureClass  *string `gorm:"type:text" json:"failure_class,omitempty"`
	FailureDetail string  `gorm:"type:text" json:"failure_detail,omitempty"`

	// Object store references
	LogsObjectKey      string `gorm:"type:text" json:"logs_object_key"`
	ArtifactsObjectKey string `gorm:"type:text" json:"artifacts_object_key"`

	// Event metadata for webhook-triggered jobs
	EventMetadata    JSONB   `gorm:"type:jsonb" json:"event_metadata"`
	ParentJobID      *string `gorm:"type:uuid" json:"parent_job_id"`
	WorkflowID       *string `gorm:"type:uuid" json:"workflow_id"`
	WorkflowNodeID   *string `gorm:"type:uuid" json:"workflow_node_id"`
	WorkflowRunID    *string `gorm:"type:uuid" json:"workflow_run_id"`
	WorkflowNodeName string  `gorm:"type:text" json:"workflow_node_name"`
	// EventID links the job to the CI event it serves: the eval job of the
	// event, and every job of the workflows the event created.
	EventID *string `gorm:"type:uuid" json:"event_id,omitempty"`

	// ActorPrincipalID is the principal that started the job. ActorIdentity is
	// the identity it used ("TYPE:VALUE"). A database trigger sets them from
	// the parent job, the workflow, or the event when the creator does not,
	// and falls back to the system principal (models.SystemPrincipalID).
	ActorPrincipalID *string `gorm:"type:uuid;default:null" json:"actor_principal_id,omitempty"`
	ActorIdentity    string  `gorm:"type:text;not null;default:''" json:"actor_identity,omitempty"`
	// RefClasses are the ref classes of the job (docs/ref-classes.md). A
	// database trigger copies them from the parent job, the workflow, or the
	// event when the creator does not set them, so child jobs and retries
	// keep the classes of the original run. Job code cannot set them.
	RefClasses pq.StringArray `gorm:"type:text[]" json:"ref_classes"`
	// The owner snapshot of the workflow of the job (workflow_owner.go). A
	// database trigger copies it from the workflow at insert and keeps it on
	// update. OwnerGroup nil means unknown.
	OwnerGroup    *string          `gorm:"column:owner_group;type:text;default:null" json:"owner_group,omitempty"`
	OwnerSubjects pq.StringArray   `gorm:"column:owner_subjects;type:text[];default:null" json:"owner_subjects,omitempty"`
	OwnerContact  *WorkflowContact `gorm:"column:owner_contact;type:jsonb;serializer:json;default:null" json:"owner_contact,omitempty"`

	// Denormalized VCS metadata for fast lookup by (repo, pr, commit).
	// Populated at job-creation time from Notes JSON; Notes remains authoritative.
	VCSRepo   *string `gorm:"type:text" json:"vcs_repo,omitempty"`
	PRNumber  *int    `gorm:"type:integer" json:"pr_number,omitempty"`
	CommitSHA *string `gorm:"type:text" json:"commit_sha,omitempty"`

	CIOrigin         string  `gorm:"type:text;default:null" json:"ci_origin,omitempty"`
	CIRepository     string  `gorm:"type:text;default:null" json:"ci_repository,omitempty"`
	CISHA            string  `gorm:"column:ci_sha;type:text;default:null" json:"ci_sha,omitempty"`
	ExecutionProfile string  `gorm:"type:text;default:null" json:"execution_profile,omitempty"`
	PolicyRevision   string  `gorm:"type:text;default:null" json:"policy_revision,omitempty"`
	PolicyRuleID     string  `gorm:"type:text;default:null" json:"policy_rule_id,omitempty"`
	ApprovalID       *string `gorm:"type:uuid" json:"approval_id,omitempty"`

	// Relationships
	User      User     `gorm:"foreignKey:UserID" json:"user,omitempty"`
	Project   *Project `gorm:"foreignKey:ProjectID" json:"project,omitempty"`
	ParentJob *Job     `gorm:"foreignKey:ParentJobID" json:"parent_job,omitempty"`

	// Resource requests/limits. Kubernetes-style quantity strings ("1", "2",
	// "500m" for CPU; "4Gi", "512Mi" for memory). Memory is limit-only -- no
	// memory request field, mirroring JobConfig and the runner shape.
	// NOT-NULL DEFAULTs in coredb/migrations/000021_job_resources.sql mean a
	// row inserted without setting these already lands on
	// cpu.request=1/cpu.limit=2/memory.limit=4Gi at the DB layer;
	// internal/resources.ParseResources validates explicit values supplied
	// via a job spec's `resources` block before they reach here.
	ResourceCPURequest  string `gorm:"column:resource_cpu_request;type:text;not null;default:'1'" json:"resource_cpu_request"`
	ResourceCPULimit    string `gorm:"column:resource_cpu_limit;type:text;not null;default:'2'" json:"resource_cpu_limit"`
	ResourceMemoryLimit string `gorm:"column:resource_memory_limit;type:text;not null;default:'4Gi'" json:"resource_memory_limit"`
	// Ephemeral (scratch) storage of the job container, in the memory
	// grammar. Empty means no request or no limit. Kubernetes applies them
	// as ephemeral-storage; Docker and containerd on a best-effort basis.
	ResourceStorageRequest string `gorm:"column:resource_storage_request;type:text;not null;default:''" json:"resource_storage_request,omitempty"`
	ResourceStorageLimit   string `gorm:"column:resource_storage_limit;type:text;not null;default:''" json:"resource_storage_limit,omitempty"`
	// ResourceMemoryScratch are the scratch directories in memory. They use
	// the memory of ResourceMemoryLimit. Empty means none.
	ResourceMemoryScratch []resources.MemoryScratch `gorm:"column:resource_memory_scratch;type:jsonb;serializer:json;default:null" json:"resource_memory_scratch,omitempty"`
	// Shifts are the resource and timeout changes a retry or a re-run
	// made to this job (see run_shifts.go). Nil for a job with no shifts.
	Shifts *RunShifts `gorm:"type:jsonb;serializer:json" json:"shifts,omitempty"`
}

// TableName specifies the table name for the model
func (Job) TableName() string {
	return "jobs"
}

// BeforeCreate maps legacy creator attribution to organization ownership.
// New job creation paths must set OrgID explicitly.
func (j *Job) BeforeCreate(_ *gorm.DB) error {
	if j.OrgID == "" {
		j.OrgID = j.UserID
	}
	return nil
}

// BeforeSave keeps failure_class consistent with status on every create and
// save: see normalizeFailureClass.
func (j *Job) BeforeSave(_ *gorm.DB) error {
	j.normalizeFailureClass()
	return nil
}

func (j *Job) OwnershipOrgID() string {
	if j == nil {
		return ""
	}
	if j.OrgID != "" {
		return j.OrgID
	}
	return j.UserID
}

// IsRunning returns true if the job is in a running state
func (j *Job) IsRunning() bool {
	return j.Status == "running"
}

// IsCancelling returns true if a graceful cancel has been requested but the
// worker has not yet confirmed the job container has stopped. This is a
// transient, non-terminal state: IsCompleted() deliberately excludes it so
// callers (log tailing, WS status filters, etc.) keep treating the job as
// "still active" until the worker lands on the terminal "cancelled" status.
func (j *Job) IsCancelling() bool {
	return j.Status == "cancelling"
}

// IsCompleted returns true if the job has reached a terminal state (success,
// failure, or confirmed cancellation). "cancelling" is intentionally NOT
// included here — it is a transient state, not a terminal one.
func (j *Job) IsCompleted() bool {
	return j.Status == "completed" || j.Status == "failed" || j.Status == "cancelled" || j.Status == "timeout"
}

// CanBeCancelled returns true if the job can be moved into the cancel flow.
// Submitted/queued jobs haven't started a container yet, so cancellation is
// immediate (handled entirely by the API layer). Running jobs transition to
// "cancelling" so the worker can drive a graceful stop. Jobs already
// cancelling, or in any terminal state, cannot be cancelled again.
func (j *Job) CanBeCancelled() bool {
	return j.Status == "submitted" || j.Status == "queued" || j.Status == "scheduling" || j.Status == "running"
}

// CanBeKilled returns true if the job can be moved into (or escalated
// within) the kill flow. Unlike CanBeCancelled, this also admits a job
// already in "cancelling": a graceful cancel that's stuck (worker slow to
// observe it, grace period still running, etc.) can always be escalated to
// an immediate kill. It cannot be re-cancelled gracefully — CanBeCancelled
// stays false for "cancelling" — because a second graceful cancel request
// has nothing new to do that the first one hasn't already triggered.
func (j *Job) CanBeKilled() bool {
	return j.CanBeCancelled() || j.IsCancelling()
}

// IsKillRequested returns true if the job's cancel-in-progress is a kill
// (immediate forced Cleanup) rather than a graceful cancel (SIGTERM +
// grace). Only meaningful while IsCancelling() is true; CancelMode is
// otherwise empty. See CancelMode's doc comment for the full rationale.
func (j *Job) IsKillRequested() bool {
	return j.CancelMode == "kill"
}

// IsRetryable returns true if the job may be retried: status is "failed",
// "cancelled", or "timeout" — every terminal-but-unsuccessful status. This is
// deliberately narrower than IsCompleted (which also admits "completed") — a
// successfully completed job has nothing to retry. A job that hit its
// execution timeout IS retryable: it never produced a usable result any more
// than a failure did, so there is no reason to withhold retry from it. Single
// source of truth for internal/jobcontrol.RetryJob and REST/CSIL retry
// authorization so they can't drift apart on which statuses qualify.
func (j *Job) IsRetryable() bool {
	return j.Status == "failed" || j.Status == "cancelled" || j.Status == "timeout"
}

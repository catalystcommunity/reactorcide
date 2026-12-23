package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/authz"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/characteristics"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/checkauth"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/config"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/corndogs"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/egress"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/imagealias"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/jobcontrol"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/jobtelemetry"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/metrics"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/objects"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/principals"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/priority"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/refclass"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/resources"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/tokencaps"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/vcs"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/worker"
)

// LogEntry represents a single log line in JSON format (matches
// worker.LogEntry)
type LogEntry struct {
	Timestamp string `json:"timestamp"`
	Stream    string `json:"stream"`
	Level     string `json:"level,omitempty"`
	Message   string `json:"message"`
}

// JobHandler handles job-related HTTP requests
type JobHandler struct {
	BaseHandler
	store            store.Store
	corndogsClient   corndogs.ClientInterface
	objectStore      objects.ObjectStore
	triggerProcessor *worker.TriggerProcessor
	// visibility is non-nil only when store also satisfies authz.RoleStore
	// (true for *postgres_store.PostgresDbStore; nil for the narrower test
	// mocks in job_handler_test.go — construction now logs a WARNING in that
	// case, see roleStoreResolver). It's consulted additively by read
	// endpoints (GetJob, ListJobs, GetJobLogs) to extend the pre-existing
	// owner-or-admin access check with "or the resource is publicly visible"
	// — see canUserViewJob. Most mutation endpoints (cancel, delete,
	// triggers) intentionally keep using the original canUserAccessJob
	// (owner-or-admin only): a wider *view* grant must never widen who can
	// *mutate* a job. KillJob is the one exception — see canUserKillJob and
	// cancelOrKillJob — because the permission matrix restricts kill to an
	// org admin of the job's org or a global admin, which is a NARROWER grant
	// than owner-or-admin, not a wider one.
	visibility *authz.Resolver
}

// NewJobHandler creates a new job handler
func NewJobHandler(store store.Store, corndogsClient corndogs.ClientInterface) *JobHandler {
	return &JobHandler{
		store:            store,
		corndogsClient:   corndogsClient,
		triggerProcessor: worker.NewTriggerProcessor(store, corndogsClient),
		visibility:       roleStoreResolver(store, "JobHandler"),
	}
}

// NewJobHandlerWithObjectStore creates a new job handler with object store
// support
func NewJobHandlerWithObjectStore(store store.Store, corndogsClient corndogs.ClientInterface, objectStore objects.ObjectStore) *JobHandler {
	triggerProcessor := worker.NewTriggerProcessor(store, corndogsClient)
	if objectStore != nil {
		// An eval's full changed-file list is kept in object storage.
		triggerProcessor.SetObjectStore(objectStore)
	}
	return &JobHandler{
		store:            store,
		corndogsClient:   corndogsClient,
		objectStore:      objectStore,
		triggerProcessor: triggerProcessor,
		visibility:       roleStoreResolver(store, "JobHandler"),
	}
}

// SetStatusUpdater wires a VCS status updater so that child jobs created via
// the /api/v1/jobs/{id}/triggers callback register as pending checks on their
// commit immediately.
func (h *JobHandler) SetStatusUpdater(u vcs.JobStatusUpdaterInterface) {
	if h.triggerProcessor != nil {
		h.triggerProcessor.SetStatusUpdater(u)
	}
}

// CreateJobRequest represents the request payload for creating a job
type CreateJobRequest struct {
	Name         string `json:"name" validate:"required,max=255"`
	Description  string `json:"description,omitempty"`
	Organization string `json:"org,omitempty"`
	WorkerClass  string `json:"worker_class,omitempty"`
	JobFile      string `json:"job_file,omitempty"`

	// Source configuration (VCS-agnostic: works with git, mercurial, svn,
	// etc.) This is the untrusted source code being tested (e.g., PR code)
	SourceURL  string `json:"source_url,omitempty"`
	SourceRef  string `json:"source_ref,omitempty"`
	SourceType string `json:"source_type" validate:"required,oneof=git copy none"`
	SourcePath string `json:"source_path,omitempty"`

	// CI Source configuration (trusted CI pipeline code - optional) This is
	// the trusted code that defines the job (e.g., test scripts, build
	// config)
	CISourceType string `json:"ci_source_type,omitempty" validate:"omitempty,oneof=git copy"`
	CISourceURL  string `json:"ci_source_url,omitempty"`
	CISourceRef  string `json:"ci_source_ref,omitempty"`

	// Runnerlib configuration
	CodeDir     string `json:"code_dir,omitempty"`
	JobDir      string `json:"job_dir,omitempty"`
	JobCommand  string `json:"job_command" validate:"required"`
	RunnerImage string `json:"runner_image,omitempty"`

	// Environment configuration
	JobEnvVars map[string]string `json:"job_env_vars,omitempty"`
	JobEnvFile string            `json:"job_env_file,omitempty"`

	// Execution settings
	TimeoutSeconds *int   `json:"timeout_seconds,omitempty"`
	Priority       *int   `json:"priority,omitempty"`
	RunAsUser      string `json:"run_as_user,omitempty"`
	QueueName      string `json:"queue_name,omitempty"`
	// RunAsAdministrator is run_as.administrator. It applies only to
	// Windows VM jobs whose guest daemon creates the job account. Omit it
	// to use the guest default (administrator).
	RunAsAdministrator *bool `json:"run_as_administrator,omitempty"`

	// ImagePullSecrets lists Kubernetes Secret NAMES for pulling the job
	// image — never credentials. The worker enforces its allowlist before
	// Kubernetes Job creation.
	ImagePullSecrets []string `json:"image_pull_secrets,omitempty"`

	// Characteristics routes this job to a queue; values must be scalar
	// (string, int, or bool -- see
	// internal/characteristics.ParseJobCharacteristics). Omitted or missing
	// "os" defaults to "linux". Overrides any QueueName set above: the submit
	// path resolves Characteristics to a queue UUID and that UUID becomes the
	// job's QueueName immediately before the Corndogs submit.
	Characteristics map[string]interface{} `json:"characteristics,omitempty"`

	// Resources declares per-job compute resource cpu.request/cpu.limit/
	// memory.limit as Kubernetes-style quantity strings (see
	// internal/resources.ParseResources). Any field left unset falls back to
	// the DB column default (cpu.request=1, cpu.limit=2, memory.limit=4Gi).
	Resources map[string]interface{} `json:"resources,omitempty"`
}

// JobResponse represents the response for job operations
type JobResponse struct {
	JobID       string    `json:"job_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	JobFile     string    `json:"job_file,omitempty"`
	Status      string    `json:"status"`
	LastError   string    `json:"last_error,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`

	// FailureClass is the structured cause of a failed, cancelled or timed
	// out job (models.FailureClasses). FailureOwner says who must act on
	// it: "pipeline" or "infrastructure". RetryCount counts automatic
	// infrastructure retries.
	FailureClass  string `json:"failure_class,omitempty"`
	FailureDetail string `json:"failure_detail,omitempty"`
	FailureOwner  string `json:"failure_owner,omitempty"`
	RetryCount    int    `json:"retry_count"`
	// Shifts are the resource and timeout changes of a retry or a re-run.
	Shifts *models.RunShifts `json:"shifts,omitempty"`

	// Source info (VCS-agnostic) - untrusted code being tested
	SourceURL  string `json:"source_url,omitempty"`
	SourceRef  string `json:"source_ref,omitempty"`
	SourceType string `json:"source_type"`
	SourcePath string `json:"source_path,omitempty"`

	// CI Source info (trusted CI pipeline code)
	CISourceType string `json:"ci_source_type,omitempty"`
	CISourceURL  string `json:"ci_source_url,omitempty"`
	CISourceRef  string `json:"ci_source_ref,omitempty"`

	// Runnerlib config
	CodeDir     string `json:"code_dir"`
	JobDir      string `json:"job_dir"`
	JobCommand  string `json:"job_command"`
	RunnerImage string `json:"runner_image"`
	// ImageAlias is the image alias that the job named, if any.
	// ImageDisplay is "alias (reference)" for an alias, else the reference
	// (internal/imagealias.Display). ImageRetryOf is the image of the
	// earlier run (display form) when a retry or a rerun got the current
	// pin of the alias.
	ImageAlias   *string           `json:"image_alias,omitempty"`
	ImageDisplay string            `json:"image_display,omitempty"`
	ImageRetryOf *string           `json:"image_retry_of,omitempty"`
	JobEnvVars   map[string]string `json:"job_env_vars,omitempty"`
	JobEnvFile   string            `json:"job_env_file,omitempty"`
	RunAsUser    string            `json:"run_as_user,omitempty"`
	// RunAsAdministrator is nil when the job did not set it.
	RunAsAdministrator *bool `json:"run_as_administrator,omitempty"`

	// ImagePullSecrets holds Kubernetes Secret names only, never values.
	ImagePullSecrets []string `json:"image_pull_secrets,omitempty"`

	// Execution info
	TimeoutSeconds int `json:"timeout_seconds"`
	Priority       int `json:"priority"`
	// PriorityLane and PriorityReason tell how the coordinator computed
	// Priority (docs/priority.md). Absent for a job made before lanes.
	PriorityLane        string                 `json:"priority_lane,omitempty"`
	PriorityReason      *models.DecisionReason `json:"priority_reason,omitempty"`
	QueueName           string                 `json:"queue_name"`
	SchedulingStartedAt *time.Time             `json:"scheduling_started_at,omitempty"`
	StartedAt           *time.Time             `json:"started_at,omitempty"`
	CompletedAt         *time.Time             `json:"completed_at,omitempty"`
	ExitCode            *int                   `json:"exit_code,omitempty"`

	// Object store references
	LogsObjectKey      string `json:"logs_object_key,omitempty"`
	ArtifactsObjectKey string `json:"artifacts_object_key,omitempty"`

	ProjectID        *string `json:"project_id,omitempty"`
	ParentJobID      *string `json:"parent_job_id,omitempty"`
	WorkflowID       *string `json:"workflow_id,omitempty"`
	WorkflowNodeID   *string `json:"workflow_node_id,omitempty"`
	WorkflowRunID    *string `json:"workflow_run_id,omitempty"`
	WorkflowNodeName string  `json:"workflow_node_name,omitempty"`

	// Actor is the principal that started the job and the identity it used.
	Actor *principals.Summary `json:"actor,omitempty"`
	// RefClasses are the ref classes of the job (docs/ref-classes.md).
	RefClasses []string `json:"ref_classes"`
}

// ListJobsResponse represents the response for listing jobs
type ListJobsResponse struct {
	Jobs   []JobResponse `json:"jobs"`
	Total  int           `json:"total"`
	Limit  int           `json:"limit"`
	Offset int           `json:"offset"`
}

// queueResolvingStore is the narrow store capability the submit path uses to
// resolve a job's characteristics to a queue UUID (find-or-create) before the
// job is persisted/submitted. Defined here on the consumer side (repo
// convention: narrow interface + type assertion on the store) so
// job_handler_test.go's mock store doesn't need to implement queue storage to
// exercise the rest of this handler. The concrete PostgresDbStore satisfies
// it via internal/store/postgres_store/queue_operations.go.
type queueResolvingStore interface {
	FindOrCreateQueueByCharacteristics(ctx context.Context, chars characteristics.Characteristics) (*models.Queue, error)
}

type orgQueueResolvingStore interface {
	FindOrCreateQueueForOrg(ctx context.Context, orgID, workerClass string, chars characteristics.Characteristics) (*models.Queue, error)
}

type jobOrganizationStore interface {
	GetOrganizationByName(ctx context.Context, name string) (*models.Organization, error)
	GetDefaultOrganization(ctx context.Context) (*models.Organization, error)
}

// CreateJob handles POST /api/v1/jobs
func (h *JobHandler) CreateJob(w http.ResponseWriter, r *http.Request) {
	var req CreateJobRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	// Get user from context
	user := checkauth.GetUserFromContext(r.Context())
	principal := checkauth.GetPrincipalFromContext(r.Context())
	if user == nil && principal == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}

	// Validate required fields
	if err := h.validateCreateJobRequest(&req); err != nil {
		// Check if this is a forbidden error (e.g., CI code URL not in
		// allowlist)
		if err == store.ErrForbidden {
			h.respondWithError(w, http.StatusForbidden, err)
		} else {
			h.respondWithError(w, http.StatusBadRequest, err)
		}
		return
	}

	// Convert request to job model
	creatorID := ""
	if user != nil {
		creatorID = user.UserID
	}
	job, err := h.createJobFromRequest(&req, creatorID)
	if err != nil {
		h.respondWithError(w, http.StatusBadRequest, err)
		return
	}

	// Resolve the job's characteristics to a queue (find-or-create) and route
	// it there before anything is persisted or submitted. queueResolvingStore
	// is a narrow interface (defined below) so tests that supply a plain
	// store.Store mock still compile; production always satisfies it via
	// postgres_store.PostgresDbStore.
	organizationStore, ok := h.store.(jobOrganizationStore)
	var organization *models.Organization
	if !ok {
		organization = &models.Organization{OrgID: creatorID, Status: models.OrganizationStatusActive}
	} else if req.Organization == "" {
		organization, err = organizationStore.GetDefaultOrganization(r.Context())
	} else {
		organization, err = organizationStore.GetOrganizationByName(r.Context(), req.Organization)
	}
	if err != nil {
		h.respondWithError(w, http.StatusBadRequest, err)
		return
	}
	if organization.Status != models.OrganizationStatusActive {
		h.respondWithError(w, http.StatusForbidden, errors.New("organization does not accept new submissions"))
		return
	}
	if principal != nil && (!principal.HasOrganization(organization.OrgID) || !principal.HasCapability(tokencaps.JobsSubmit)) {
		h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
		return
	}
	if reason := shedManualRunRefusal(r.Context(), h.store, organization.OrgID); reason != "" {
		respondShedRefused(w, reason)
		return
	}
	job.OrgID = organization.OrgID
	principals.ApplyToJob(job, requestActor(r.Context(), h.store))
	job.WorkerClass = req.WorkerClass
	if job.WorkerClass == "" {
		job.WorkerClass = "default"
	}
	// The image alias of the job, before the queue: an alias or a VM image
	// adds the image_digest characteristic (internal/imagealias).
	if _, err := imagealias.ResolveJob(r.Context(), h.store, job); err != nil {
		if refused, ok := imagealias.IsRefused(err); ok {
			status := http.StatusBadRequest
			if refused.Code == imagealias.CodeImagePolicy {
				status = http.StatusForbidden
			}
			h.respondWithJSON(w, status, ErrorResponse{Error: refused.Code, Message: refused.Message})
			return
		}
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}
	// A job with egress control waits for a worker with an egress proxy.
	egress.RouteJob(r.Context(), h.store, job)
	if qs, ok := h.store.(orgQueueResolvingStore); ok {
		queue, err := qs.FindOrCreateQueueForOrg(r.Context(), job.OrgID, job.WorkerClass, job.Characteristics)
		if err != nil {
			h.respondWithError(w, http.StatusInternalServerError, fmt.Errorf("failed to resolve queue: %w", err))
			return
		}
		job.QueueName = queue.QueueUUID
	} else if qs, ok := h.store.(queueResolvingStore); ok {
		queue, queueErr := qs.FindOrCreateQueueByCharacteristics(r.Context(), job.Characteristics)
		if queueErr != nil {
			h.respondWithError(w, http.StatusInternalServerError, queueErr)
			return
		}
		job.QueueName = queue.QueueUUID
	}

	// The organization image policy (build_settings_handler.go). The claim
	// checks it again, for jobs that other paths create.
	if reason := imagePolicyRefusal(r.Context(), h.store, job); reason != "" {
		h.respondWithJSON(w, http.StatusForbidden, ErrorResponse{Error: "image_policy", Message: reason})
		return
	}

	// An eval submitted through the API is a `manual` CI event. An
	// Idempotency-Key repeat returns the job the first request created.
	manualEvent, existingJob, err := h.prepareManualEvent(r.Context(), r, job, creatorID)
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		h.respondWithError(w, http.StatusBadRequest, err)
		return
	case errors.Is(err, errIdempotencyInProgress):
		h.respondWithJSON(w, http.StatusConflict, ErrorResponse{Error: "conflict", Message: err.Error()})
		return
	case err != nil:
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	case existingJob != nil:
		// The key is shared within the organization; only a caller who may
		// read the first job gets it back.
		if !h.canSubjectAccessJob(r.Context(), user, existingJob, tokencaps.JobsRead) {
			h.respondWithJSON(w, http.StatusConflict, ErrorResponse{Error: "conflict", Message: "this Idempotency-Key was already used"})
			return
		}
		h.respondWithJSON(w, http.StatusOK, h.jobToResponse(existingJob))
		return
	}

	// A job with no CI event and no parent gets the "manual" ref classes.
	applyManualRefClasses(r.Context(), h.store, job)
	// The worker class conditions (ref classes, protected) apply to a REST
	// submit as to a workflow node. Fail closed.
	if err := worker.CheckWorkerClassAdmission(r.Context(), h.store, job.OrgID, job.WorkerClass, job.RefClasses, job.ExecutionProfile, nil); err != nil {
		h.finishManualEvent(r.Context(), manualEvent, job, false)
		h.respondWithJSON(w, http.StatusForbidden, ErrorResponse{Error: "worker_class_refused", Message: err.Error()})
		return
	}
	// The lane and group shifts give the queue priority; a requested
	// priority moves the job inside its lane only (docs/priority.md).
	priority.Assign(r.Context(), h.store, job)

	// Create job in database
	if err := h.store.CreateJob(r.Context(), job); err != nil {
		h.finishManualEvent(r.Context(), manualEvent, job, false)
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}
	h.finishManualEvent(r.Context(), manualEvent, job, true)

	// Record job submission metric
	sourceTypeStr := ""
	if job.SourceType != nil {
		sourceTypeStr = string(*job.SourceType)
	}
	metrics.RecordJobSubmission(job.QueueName, sourceTypeStr)

	// Submit job to Corndogs queue
	if h.corndogsClient != nil {
		// Dereference pointer fields for payload
		sourceTypeStr := ""
		if job.SourceType != nil {
			sourceTypeStr = string(*job.SourceType)
		}
		sourceURL := ""
		if job.SourceURL != nil {
			sourceURL = *job.SourceURL
		}
		sourceRef := ""
		if job.SourceRef != nil {
			sourceRef = *job.SourceRef
		}
		sourcePath := ""
		if job.SourcePath != nil {
			sourcePath = *job.SourcePath
		}

		taskPayload := &corndogs.TaskPayload{
			JobID:   job.JobID,
			JobType: "run",
			Config: map[string]interface{}{
				"image":       job.RunnerImage,
				"command":     job.JobCommand,
				"working_dir": job.JobDir,
				"timeout":     job.TimeoutSeconds,
				"code_dir":    job.CodeDir,
				"job_dir":     job.JobDir,
			},
			Source: map[string]interface{}{
				"type":        sourceTypeStr,
				"url":         sourceURL,
				"ref":         sourceRef,
				"source_path": sourcePath,
			},
			Metadata: map[string]interface{}{
				"user_id":      job.UserID,
				"submitted_at": job.CreatedAt,
				"name":         job.Name,
				"description":  job.Description,
			},
		}

		// Add environment variables if present
		if job.JobEnvVars != nil {
			taskPayload.Config["environment"] = job.JobEnvVars
		}
		if job.JobEnvFile != "" {
			taskPayload.Config["env_file"] = job.JobEnvFile
		}

		task, err := h.corndogsClient.SubmitTaskToQueue(r.Context(), job.QueueName, taskPayload, int64(job.Priority))
		if err != nil {
			// Log error but don't fail the request - job is in DB
			log.Printf("ERROR: Failed to submit task to Corndogs - job_id=%s job_name=%s queue=%s error=%v",
				job.JobID, job.Name, job.QueueName, err)
			job.Status = "failed"
			job.LastError = fmt.Sprintf("failed to submit to Corndogs: %v", err)
			job.SetFailure(models.FailureClassPlatform, "queue submission")
			metrics.RecordJobFinished(job.Status, models.FailureClassPlatform, job.QueueName)
			// Record failed submission metric
			metrics.RecordCornDogsTaskSubmission(job.QueueName, false)
			if err := h.store.UpdateJob(r.Context(), job); err != nil {
				log.Printf("ERROR: Failed to record queue submission failure - job_id=%s error=%v", job.JobID, err)
			}
		} else {
			// Record successful submission metric
			metrics.RecordCornDogsTaskSubmission(job.QueueName, true)
			// A worker can claim the task before this write; do not overwrite it.
			if err := worker.RecordQueueSubmission(r.Context(), h.store, job, task.Uuid, task.CurrentState); err != nil {
				log.Printf("ERROR: Failed to update job after Corndogs submission - job_id=%s error=%v", job.JobID, err)
			}
		}
	}

	// Return created job
	response := h.jobToResponse(job)
	describeJobActors(r.Context(), h.store, []JobResponse{response})
	h.respondWithJSON(w, http.StatusCreated, response)
}

// GetJob handles GET /api/v1/jobs/{job_id}
func (h *JobHandler) GetJob(w http.ResponseWriter, r *http.Request) {
	jobID := h.getID(r, "job_id")
	if jobID == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	job, err := h.store.GetJobByID(r.Context(), jobID)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}

	// Check if user can access this job. GetJob is a read endpoint, so it
	// additionally grants access when the job is publicly visible (see
	// canUserViewJob) — unlike the mutation endpoints below, which keep the
	// original owner-or-admin-only canUserAccessJob.
	user := checkauth.GetUserFromContext(r.Context())
	if user == nil && checkauth.GetPrincipalFromContext(r.Context()) == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}

	if !h.canSubjectAccessJob(r.Context(), user, job, tokencaps.JobsRead) {
		h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
		return
	}

	response := h.jobToResponse(job)
	describeJobActors(r.Context(), h.store, []JobResponse{response})
	h.respondWithJSON(w, http.StatusOK, response)
}

// jobsVisibleToStore is the narrow store capability that lets ListJobs push
// visibility filtering into SQL instead of fetching a LIMIT/OFFSET page and
// then filtering it down in Go. See postgres_store/visibility_operations.go's
// ListJobsVisibleTo.
//
// Why this exists (code-review finding, "pagination before visibility
// filtering breaks lists"): ListJobs used to always fetch a page via
// h.store.ListJobs(filters, limit, offset) and THEN call
// authz.FilterVisibleJobs on the page — when the store also relaxed
// parseFilters' forced user_id scoping (see roleStoreResolver), that
// combination could return a page shorter than `limit` (or empty) even though
// more visible rows existed past the offset, and reported Total as the
// post-filtered page length instead of a real count. ListJobs now only ever
// does ONE of two things: (1) when the store implements jobsVisibleToStore
// and h.visibility is non-nil, push the visibility predicate into SQL via
// ListJobsVisibleTo, so LIMIT/OFFSET and COUNT(*) both operate on the
// already-filtered set — exact pagination, exact Total; or (2) fall back to
// the pre-authz behavior in full (parseFilters' STRICT own-jobs-only scoping,
// no post-filter at all) via parseFiltersStrict — never the broken middle
// combination of relaxed SQL scoping plus a post-query filter.
type jobsVisibleToStore interface {
	ListJobsVisibleTo(ctx context.Context, viewerID string, isGlobalAdmin bool, filters map[string]interface{}, limit, offset int) ([]models.Job, int64, error)
}

// ListJobs handles GET /api/v1/jobs
func (h *JobHandler) ListJobs(w http.ResponseWriter, r *http.Request) {
	user := checkauth.GetUserFromContext(r.Context())
	principal := checkauth.GetPrincipalFromContext(r.Context())
	if user == nil && principal == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}

	limit, offset := h.parsePagination(r)
	if user == nil {
		if !principal.HasCapability(tokencaps.JobsRead) {
			h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
			return
		}
		filters := h.commonJobQueryFilters(r)
		jobs := make([]models.Job, 0)
		if principal.AllOrganizations {
			var err error
			jobs, err = h.store.ListJobs(r.Context(), filters, limit, offset)
			if err != nil {
				h.respondWithError(w, http.StatusInternalServerError, err)
				return
			}
		} else {
			for _, orgID := range principal.OrganizationIDs {
				scoped := maps.Clone(filters)
				scoped["org_id"] = orgID
				rows, err := h.store.ListJobs(r.Context(), scoped, 0, 0)
				if err != nil {
					h.respondWithError(w, http.StatusInternalServerError, err)
					return
				}
				jobs = append(jobs, rows...)
			}
			if offset < len(jobs) {
				jobs = jobs[offset:]
			} else {
				jobs = nil
			}
			if len(jobs) > limit {
				jobs = jobs[:limit]
			}
		}
		responses := make([]JobResponse, len(jobs))
		for i := range jobs {
			responses[i] = h.jobToResponse(&jobs[i])
		}
		describeJobActors(r.Context(), h.store, responses)
		h.respondWithJSON(w, http.StatusOK, ListJobsResponse{Jobs: responses, Total: len(responses), Limit: limit, Offset: offset})
		return
	}

	// Primary path: SQL-side visibility filtering with exact pagination and
	// Total (see jobsVisibleToStore's doc comment).
	// A user-delegated token never exceeds the token: it needs jobs:read,
	// and it sees only the organizations of the token.
	if principal != nil && !principal.HasCapability(tokencaps.JobsRead) {
		h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
		return
	}
	if jvs, ok := h.store.(jobsVisibleToStore); ok && h.visibility != nil {
		id := authz.IdentityFromUser(user)
		isGlobalAdmin, err := h.visibility.IsGlobalAdmin(r.Context(), id)
		if err != nil {
			h.respondWithError(w, http.StatusInternalServerError, err)
			return
		}

		filters := h.parseFilters(r, user)
		if principal != nil && !principal.AllOrganizations {
			filters["org_ids"] = append([]string(nil), principal.OrganizationIDs...)
		}
		jobs, total, err := jvs.ListJobsVisibleTo(r.Context(), user.UserID, isGlobalAdmin, filters, limit, offset)
		if err != nil {
			h.respondWithError(w, http.StatusInternalServerError, err)
			return
		}

		jobResponses := make([]JobResponse, len(jobs))
		for i, job := range jobs {
			jobResponses[i] = h.jobToResponse(&job)
		}
		describeJobActors(r.Context(), h.store, jobResponses)
		h.respondWithJSON(w, http.StatusOK, ListJobsResponse{
			Jobs:   jobResponses,
			Total:  int(total),
			Limit:  limit,
			Offset: offset,
		})
		return
	}

	// Fallback: the wired store doesn't support SQL-side visibility (or
	// h.visibility is nil). Use the strict pre-authz own-jobs-only scoping
	// unconditionally — see parseFiltersStrict — and no post-query filter, so
	// pagination and Total (still an approximation: Total is the page length,
	// same as always in this fallback) are at least self-consistent again
	// instead of silently short-paging.
	filters := h.parseFiltersStrict(r, user)
	jobs, err := h.store.ListJobs(r.Context(), filters, limit, offset)
	if err != nil {
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}

	jobResponses := make([]JobResponse, len(jobs))
	for i, job := range jobs {
		jobResponses[i] = h.jobToResponse(&job)
	}
	describeJobActors(r.Context(), h.store, jobResponses)
	h.respondWithJSON(w, http.StatusOK, ListJobsResponse{
		Jobs:   jobResponses,
		Total:  len(jobResponses),
		Limit:  limit,
		Offset: offset,
	})
}

// CancelJob handles PUT /api/v1/jobs/{job_id}/cancel
//
// Graceful cancel: submitted/queued jobs (never started) are cancelled
// outright; running jobs are moved to "cancelling" so the worker's
// cancel-poll drives a graceful JobRunner.Stop (SIGTERM, runnerlib cleanup
// hooks, then forced kill after the configured grace).CancelJob, which is the
// shared implementation this handler and the future CSIL UI service both
// call.
//
// Authz here is unchanged from the pre-existing behavior (owner or admin) —
// this matches) the resource owner; finer-grained project-owner/org-admin
// scoping is what authz.Resolver.Capabilities computes for the CSIL UI
// service (internal/uiapi/ui_jobcontrol.go's CancelJob).
func (h *JobHandler) CancelJob(w http.ResponseWriter, r *http.Request) {
	h.cancelOrKillJob(w, r, false)
}

// KillJob handles POST /api/v1/jobs/{job_id}/kill
//
// Admin kill: immediate forced container/pod removal, no SIGTERM grace, no
// guarantee runnerlib's cleanup hooks run. See internal/jobcontrol.KillJob.
//
// Authz:UserID — org == user in this schema, so unlike cancel this is NOT the
// same as "the job's creator") or a global admin — see canUserKillJob, which
// mirrors internal/uiapi/ui_jobcontrol.go's KillJob
// (authz.Resolver.RequireOrgAdmin(ctx, id, job.UserID)) exactly so REST and
// the CSIL UI service can't drift apart on this security-sensitive check.
func (h *JobHandler) KillJob(w http.ResponseWriter, r *http.Request) {
	h.cancelOrKillJob(w, r, true)
}

func (h *JobHandler) cancelOrKillJob(w http.ResponseWriter, r *http.Request, kill bool) {
	jobID := h.getID(r, "job_id")
	if jobID == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	job, err := h.store.GetJobByID(r.Context(), jobID)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}

	// Check if user can access this job
	user := checkauth.GetUserFromContext(r.Context())
	if user == nil && checkauth.GetPrincipalFromContext(r.Context()) == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}

	if kill {
		killAllowed := false
		if checkauth.GetPrincipalFromContext(r.Context()) != nil {
			killAllowed = h.canSubjectAccessJob(r.Context(), user, job, tokencaps.JobsCancel)
		} else {
			killAllowed = h.canUserKillJob(r.Context(), user, job)
		}
		if !killAllowed {
			h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
			return
		}
	} else if !h.canSubjectAccessJob(r.Context(), user, job, tokencaps.JobsCancel) {
		h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
		return
	}

	// Check if the job can be cancelled/killed. Kill additionally admits an
	// already-"cancelling" job (models.Job.CanBeKilled): it can escalate a
	// stuck graceful cancel to an immediate kill, whereas a second graceful
	// cancel request has nothing new to do (models.Job.CanBeCancelled stays
	// false for "cancelling"). See internal/jobcontrol.transitionJob, which
	// re-checks this same distinction race-safely at the guarded-update layer
	// — this is just a fast local pre-check.
	allowed := job.CanBeCancelled()
	if kill {
		allowed = job.CanBeKilled()
	}
	if !allowed {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	var updated *models.Job
	if kill {
		updated, err = jobcontrol.KillJob(r.Context(), h.store, h.corndogsClient, job)
	} else {
		updated, err = jobcontrol.CancelJob(r.Context(), h.store, h.corndogsClient, job)
	}
	if err != nil {
		if errors.Is(err, jobcontrol.ErrNotCancellable) {
			h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
			return
		}
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}

	response := h.jobToResponse(updated)
	h.respondWithJSON(w, http.StatusOK, response)
}

// RetryJob handles POST /api/v1/jobs/{job_id}/retry.
//
// Retries a single job in place — same workflow, same workflow node (if any)
// — by cloning its spec into a brand-new job row and resubmitting. See
// internal/jobcontrol.RetryJob, the shared implementation this handler and
// the future CSIL UI service both call.
//
// Authz: same tier as CancelJob (owner-or-admin via canUserAccessJob); it's
// scoped like cancel.
func (h *JobHandler) RetryJob(w http.ResponseWriter, r *http.Request) {
	jobID := h.getID(r, "job_id")
	if jobID == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	job, err := h.store.GetJobByID(r.Context(), jobID)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}

	user := checkauth.GetUserFromContext(r.Context())
	if user == nil && checkauth.GetPrincipalFromContext(r.Context()) == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}
	if !h.canSubjectAccessJob(r.Context(), user, job, tokencaps.JobsRetry) {
		h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
		return
	}

	// Fast local pre-check, same pattern as cancelOrKillJob — the
	// authoritative check is models.Job.IsRetryable inside
	// jobcontrol.RetryJob itself.
	if !job.IsRetryable() {
		respondNotRetryable(&h.BaseHandler, w, jobcontrol.JobNotRetryable(job))
		return
	}
	// The body may set only shifts (D18, D25); any other change is refused.
	shifts, ok := readShiftsBody(&h.BaseHandler, w, r)
	if !ok {
		return
	}

	newJob, err := jobcontrol.RetryJobWithShifts(r.Context(), h.store, h.corndogsClient, job, shifts)
	if err != nil {
		if errors.Is(err, jobcontrol.ErrNotRetryable) {
			respondNotRetryable(&h.BaseHandler, w, err)
			return
		}
		if errors.Is(err, jobcontrol.ErrWorkerClassRefused) {
			h.respondWithJSON(w, http.StatusForbidden, ErrorResponse{Error: "worker_class_refused", Message: err.Error()})
			return
		}
		if errors.Is(err, jobcontrol.ErrImageGone) {
			h.respondWithJSON(w, http.StatusConflict, ErrorResponse{Error: "image_gone", Message: err.Error()})
			return
		}
		if jobcontrol.IsShiftError(err) {
			respondShiftError(&h.BaseHandler, w, err)
			return
		}
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}

	response := h.jobToResponse(newJob)
	h.respondWithJSON(w, http.StatusCreated, response)
}

// DeleteJob handles DELETE /api/v1/jobs/{job_id}
func (h *JobHandler) DeleteJob(w http.ResponseWriter, r *http.Request) {
	jobID := h.getID(r, "job_id")
	if jobID == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	job, err := h.store.GetJobByID(r.Context(), jobID)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}

	// Check if user can access this job
	user := checkauth.GetUserFromContext(r.Context())
	if user == nil && checkauth.GetPrincipalFromContext(r.Context()) == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}

	// Only admins or job owners can delete jobs
	if !h.canSubjectAccessJob(r.Context(), user, job, tokencaps.JobsCancel) {
		h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
		return
	}

	if h.objectStore != nil {
		if err := jobtelemetry.DeleteJob(r.Context(), h.objectStore, jobID); err != nil {
			h.respondWithError(w, http.StatusInternalServerError, err)
			return
		}
	}

	if err := h.store.DeleteJob(r.Context(), jobID); err != nil {
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// GetJobMetrics handles GET /api/v1/jobs/{job_id}/metrics.
func (h *JobHandler) GetJobMetrics(w http.ResponseWriter, r *http.Request) {
	jobID := h.getID(r, "job_id")
	if jobID == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	job, err := h.store.GetJobByID(r.Context(), jobID)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}
	user := checkauth.GetUserFromContext(r.Context())
	if user == nil && checkauth.GetPrincipalFromContext(r.Context()) == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}
	if !h.canSubjectAccessJob(r.Context(), user, job, tokencaps.LogsRead) {
		h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
		return
	}
	if h.objectStore == nil {
		h.respondWithError(w, http.StatusServiceUnavailable, store.ErrServiceUnavailable)
		return
	}
	from, err := jobtelemetry.ParseOptionalTime(r.URL.Query().Get("from"))
	if err != nil {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	to, err := jobtelemetry.ParseOptionalTime(r.URL.Query().Get("to"))
	if err != nil || (from != nil && to != nil && from.After(*to)) {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	maxPoints := 0
	if raw := r.URL.Query().Get("max_points"); raw != "" {
		maxPoints, err = strconv.Atoi(raw)
		if err != nil || maxPoints < 1 || maxPoints > jobtelemetry.MaxPointsPerSeries {
			h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
			return
		}
	}
	result, err := jobtelemetry.QueryMetrics(r.Context(), h.objectStore, jobtelemetry.Query{
		JobID: jobID, From: from, To: to, Metrics: r.URL.Query()["metric"], MaxPoints: maxPoints, Cursor: r.URL.Query().Get("cursor"),
	})
	if err != nil {
		if errors.Is(err, jobtelemetry.ErrInvalidCursor) {
			h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
			return
		}
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}
	h.respondWithJSON(w, http.StatusOK, result)
}

// GetJobLogs handles GET /api/v1/jobs/{job_id}/logs Query parameters:
//   - stream: "stdout", "stderr", or "combined" (default: "combined")
func (h *JobHandler) GetJobLogs(w http.ResponseWriter, r *http.Request) {
	jobID := h.getID(r, "job_id")
	if jobID == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	job, err := h.store.GetJobByID(r.Context(), jobID)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}

	// Check if user can access this job. Read endpoint: also allow public
	// visibility, same as GetJob.
	user := checkauth.GetUserFromContext(r.Context())
	if user == nil && checkauth.GetPrincipalFromContext(r.Context()) == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}

	if !h.canSubjectAccessJob(r.Context(), user, job, tokencaps.LogsRead) {
		h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
		return
	}

	// Check if object store is configured
	if h.objectStore == nil {
		h.respondWithError(w, http.StatusServiceUnavailable, store.ErrServiceUnavailable)
		return
	}

	// Get the stream parameter (default to combined)
	stream := r.URL.Query().Get("stream")
	if stream == "" {
		stream = "combined"
	}

	if stream != "stdout" && stream != "stderr" && stream != "combined" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	// New workers write immutable batches. Read these first. Keep the old
	// objects as a compatibility fallback for jobs that ran before this
	// format.
	type streamedEntry struct {
		entry  jobtelemetry.LogEntry
		stream string
	}
	var immutable []streamedEntry
	streams := []string{stream}
	if stream == "combined" {
		streams = []string{"stdout", "stderr"}
	}
	for _, selected := range streams {
		entries, readErr := jobtelemetry.ReadLogEntries(r.Context(), h.objectStore, jobID, selected)
		if readErr != nil {
			h.respondWithError(w, http.StatusInternalServerError, readErr)
			return
		}
		for _, entry := range entries {
			immutable = append(immutable, streamedEntry{entry: entry, stream: selected})
		}
	}
	if len(immutable) > 0 {
		sort.SliceStable(immutable, func(i, j int) bool {
			return immutable[i].entry.ObservedAt.Before(immutable[j].entry.ObservedAt)
		})
		apiEntries := make([]LogEntry, 0, len(immutable))
		for _, item := range immutable {
			apiEntries = append(apiEntries, LogEntry{Timestamp: item.entry.ObservedAt.Format(time.RFC3339Nano), Stream: item.stream, Level: item.entry.Level, Message: item.entry.Message})
		}
		content, marshalErr := json.Marshal(apiEntries)
		if marshalErr != nil {
			h.respondWithError(w, http.StatusInternalServerError, marshalErr)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(content)
		return
	}

	// Build log object keys based on job ID Log format:
	// logs/{job_id}/{stdout|stderr}.json (JSON array format)
	var logContent []byte

	switch stream {
	case "stdout":
		key := fmt.Sprintf("logs/%s/stdout.json", jobID)
		content, err := h.fetchLogContent(r.Context(), key)
		if err != nil {
			if err == objects.ErrNotFound {
				h.respondWithError(w, http.StatusNotFound, store.ErrNotFound)
				return
			}
			h.respondWithError(w, http.StatusInternalServerError, err)
			return
		}
		logContent = content

	case "stderr":
		key := fmt.Sprintf("logs/%s/stderr.json", jobID)
		content, err := h.fetchLogContent(r.Context(), key)
		if err != nil {
			if err == objects.ErrNotFound {
				h.respondWithError(w, http.StatusNotFound, store.ErrNotFound)
				return
			}
			h.respondWithError(w, http.StatusInternalServerError, err)
			return
		}
		logContent = content

	case "combined":
		// Fetch both stdout and stderr, combine them into a single sorted
		// array
		stdoutKey := fmt.Sprintf("logs/%s/stdout.json", jobID)
		stderrKey := fmt.Sprintf("logs/%s/stderr.json", jobID)

		stdoutContent, stdoutErr := h.fetchLogContent(r.Context(), stdoutKey)
		stderrContent, stderrErr := h.fetchLogContent(r.Context(), stderrKey)

		// If both are not found, return 404
		if stdoutErr == objects.ErrNotFound && stderrErr == objects.ErrNotFound {
			h.respondWithError(w, http.StatusNotFound, store.ErrNotFound)
			return
		}

		// Handle other errors
		if stdoutErr != nil && stdoutErr != objects.ErrNotFound {
			h.respondWithError(w, http.StatusInternalServerError, stdoutErr)
			return
		}
		if stderrErr != nil && stderrErr != objects.ErrNotFound {
			h.respondWithError(w, http.StatusInternalServerError, stderrErr)
			return
		}

		// Merge JSON arrays and sort by timestamp
		combined, err := h.mergeAndSortLogArrays(stdoutContent, stderrContent)
		if err != nil {
			h.respondWithError(w, http.StatusInternalServerError, err)
			return
		}
		logContent = combined
	}

	// Return logs as JSON
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(logContent)))
	w.WriteHeader(http.StatusOK)
	w.Write(logContent)
}

// SubmitTriggersResponse represents the response for trigger submission
type SubmitTriggersResponse struct {
	CreatedJobIDs []string                        `json:"created_job_ids"`
	Count         int                             `json:"count"`
	Workflows     []worker.TriggerWorkflowOutcome `json:"workflows,omitempty"`
}

// triggerSubmissionLimit bounds one trigger submission.
const triggerSubmissionLimit = 10 * time.Minute

// SubmitTriggers handles POST /api/v1/jobs/{job_id}/triggers. It is
// idempotent for one operation_id of one parent job: a repeat returns the
// workflows of the first submission.
func (h *JobHandler) SubmitTriggers(w http.ResponseWriter, r *http.Request) {
	jobID := h.getID(r, "job_id")
	if jobID == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	parentJob, err := h.store.GetJobByID(r.Context(), jobID)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}

	// Only the running parent job itself can submit its triggers, with its
	// bound job token. A child job inherits the ref classes, the event, and
	// the trusted CI authority of its parent. Any other credential (a user
	// session, a service token, the admin token) could otherwise attach new
	// jobs to a completed production job and launder its authority
	// (docs/ui-auth.md, "API Credential Subjects").
	user := checkauth.GetUserFromContext(r.Context())
	principal := checkauth.GetPrincipalFromContext(r.Context())
	if user == nil && principal == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}
	if !canSubmitTriggersFor(principal, parentJob) {
		h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
		return
	}
	// A job that is not an event's eval creates dynamic jobs; the
	// organization or project may forbid that.
	if h.refuseDynamicJobs(r.Context(), w, parentJob) {
		return
	}

	// Read request body
	body, err := io.ReadAll(r.Body)
	if err != nil {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	if err := h.validateTriggerAuthorityFields(body); err != nil {
		h.respondWithError(w, http.StatusForbidden, err)
		return
	}

	// The submission does not depend on the connection. A client or a gateway
	// that stops waiting must not leave a part of the workflows. The client
	// sends the same submission again: it waits for the first one through the
	// lock, and then gets the workflows that exist (ensureWorkflow finds them
	// by event or by operation ID).
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), triggerSubmissionLimit)
	defer cancel()
	var result worker.TriggerProcessingResult
	process := func(ctx context.Context) error {
		var processErr error
		result, processErr = h.triggerProcessor.ProcessTriggersFromDataWithOutcomes(ctx, body, "", parentJob)
		return processErr
	}
	if locker, ok := h.store.(store.TriggerSubmissionLocker); ok {
		var acquired bool
		acquired, err = locker.WithTriggerSubmissionLock(ctx, parentJob.JobID, process)
		if err == nil && !acquired {
			w.Header().Set("Retry-After", "2")
			h.respondWithJSON(w, http.StatusConflict, ErrorResponse{Error: "submission_in_progress",
				Message: "an earlier submission of this job is still running; send the same request again"})
			return
		}
	} else {
		err = process(ctx)
	}
	if err != nil {
		log.Printf("trigger processing failed for parent job %s: %v", parentJob.JobID, err)
		if worker.IsInvalidTriggerError(err) {
			h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
			return
		}
		h.respondWithError(w, http.StatusInternalServerError, fmt.Errorf("trigger processing failed"))
		return
	}

	if result.CreatedJobIDs == nil {
		result.CreatedJobIDs = []string{}
	}

	h.respondWithJSON(w, http.StatusCreated, SubmitTriggersResponse{
		CreatedJobIDs: result.CreatedJobIDs,
		Count:         len(result.CreatedJobIDs),
		Workflows:     result.Workflows,
	})
}

// canSubmitTriggersFor reports whether principal may submit triggers for
// parent: only the bound job token of parent, while parent runs.
func canSubmitTriggersFor(principal *checkauth.Principal, parent *models.Job) bool {
	if principal == nil || parent == nil || principal.CredentialType != "job_token" {
		return false
	}
	if principal.BoundJobID == "" || principal.BoundJobID != parent.JobID {
		return false
	}
	if !principal.HasCapability(tokencaps.JobsSubmit) || !principal.HasOrganization(parent.OrgID) {
		return false
	}
	return parent.Status == "running" || parent.Status == "scheduling"
}

func (h *JobHandler) validateTriggerAuthorityFields(body []byte) error {
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		return store.ErrInvalidInput
	}
	var walk func(any) error
	walk = func(current any) error {
		switch typed := current.(type) {
		case map[string]any:
			for key, child := range typed {
				if key == "org" || key == "org_id" || key == "organization" {
					return errors.New("trigger payload cannot select an organization")
				}
				if (key == "source_url" || key == "ci_source_url") && child != nil {
					if text, ok := child.(string); ok && text != "" {
						if err := h.validateCiCodeURL(text); err != nil {
							return err
						}
					}
				}
				if err := walk(child); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range typed {
				if err := walk(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(value)
}

// fetchLogContent retrieves log content from object storage
func (h *JobHandler) fetchLogContent(ctx context.Context, key string) ([]byte, error) {
	reader, err := h.objectStore.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer reader.Close()

	content, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("failed to read log content: %w", err)
	}

	return content, nil
}

// mergeAndSortLogArrays merges two JSON log arrays and sorts by timestamp
func (h *JobHandler) mergeAndSortLogArrays(stdoutContent, stderrContent []byte) ([]byte, error) {
	var allEntries []LogEntry

	// Parse stdout entries if present
	if len(stdoutContent) > 0 {
		var stdoutEntries []LogEntry
		if err := json.Unmarshal(stdoutContent, &stdoutEntries); err != nil {
			return nil, fmt.Errorf("failed to parse stdout logs: %w", err)
		}
		allEntries = append(allEntries, stdoutEntries...)
	}

	// Parse stderr entries if present
	if len(stderrContent) > 0 {
		var stderrEntries []LogEntry
		if err := json.Unmarshal(stderrContent, &stderrEntries); err != nil {
			return nil, fmt.Errorf("failed to parse stderr logs: %w", err)
		}
		allEntries = append(allEntries, stderrEntries...)
	}

	// Sort by timestamp
	sort.Slice(allEntries, func(i, j int) bool {
		return allEntries[i].Timestamp < allEntries[j].Timestamp
	})

	// Marshal back to JSON
	result, err := json.Marshal(allEntries)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal combined logs: %w", err)
	}

	return result, nil
}

func (h *JobHandler) validateCreateJobRequest(req *CreateJobRequest) error {
	if req.Name == "" {
		return store.ErrInvalidInput
	}

	if req.JobCommand == "" {
		return store.ErrInvalidInput
	}

	if req.SourceType != "git" && req.SourceType != "copy" && req.SourceType != "none" {
		return store.ErrInvalidInput
	}

	if req.SourceType == "git" && req.SourceURL == "" {
		return store.ErrInvalidInput
	}

	if req.SourceType == "copy" && req.SourcePath == "" {
		return store.ErrInvalidInput
	}
	if _, err := worker.NormalizeRunAsUser(req.RunAsUser); err != nil {
		return store.ErrInvalidInput
	}
	if err := worker.ValidateImagePullSecretNames(req.ImagePullSecrets); err != nil {
		return store.ErrInvalidInput
	}

	// Validate CI source fields if provided
	if req.CISourceType != "" {
		if req.CISourceType != "git" && req.CISourceType != "copy" {
			return store.ErrInvalidInput
		}

		if req.CISourceType == "git" && req.CISourceURL == "" {
			return store.ErrInvalidInput
		}

		if req.CISourceType == "copy" {
			// Copy type not supported for security - could allow local path
			// injection
			log.Printf("WARNING: Rejected ci_source_type 'copy' - not yet supported for security reasons")
			return store.ErrInvalidInput
		}

		// Validate CI code URL against allowlist
		if req.CISourceURL != "" {
			if err := h.validateCiCodeURL(req.CISourceURL); err != nil {
				return err
			}
		}
	}

	return nil
}

// validateCiCodeURL validates that a CI source URL is in the allowlist
// Returns store.ErrForbidden if the URL is not allowed
func (h *JobHandler) validateCiCodeURL(ciSourceURL string) error {
	// Get the allowlist from config
	allowlist := config.CiCodeAllowlist

	// If allowlist is empty, warn but allow (not recommended for production)
	if allowlist == "" {
		log.Printf("WARNING: REACTORCIDE_CI_CODE_ALLOWLIST is not configured - all CI code URLs are allowed. " +
			"This is a security risk and not recommended for production.")
		return nil
	}

	// Parse the comma-separated allowlist
	allowedURLs := strings.Split(allowlist, ",")

	// Normalize the CI source URL
	normalizedCIURL := vcs.NormalizeRepoURL(ciSourceURL)

	// Check if the URL is in the allowlist
	for _, allowedURL := range allowedURLs {
		allowedURL = strings.TrimSpace(allowedURL)
		if allowedURL == "" {
			continue
		}

		// Use URL matching to handle different formats
		if vcs.MatchRepoURL(ciSourceURL, allowedURL) {
			return nil
		}
	}

	// URL not in allowlist - log and return forbidden error
	log.Printf("SECURITY: Rejected CI source URL not in allowlist: %s (normalized: %s)", ciSourceURL, normalizedCIURL)
	return store.ErrForbidden
}

func (h *JobHandler) createJobFromRequest(req *CreateJobRequest, userID string) (*models.Job, error) {
	// Convert source type string to SourceType enum
	var sourceType models.SourceType
	switch req.SourceType {
	case "git":
		sourceType = models.SourceTypeGit
	case "copy":
		sourceType = models.SourceTypeCopy
	default:
		sourceType = models.SourceTypeNone
	}

	job := &models.Job{
		UserID:      userID,
		Name:        req.Name,
		Description: req.Description,
		JobFile:     req.JobFile,
		Status:      "submitted",

		SourceURL:  &req.SourceURL,
		SourceRef:  &req.SourceRef,
		SourceType: &sourceType,
		SourcePath: &req.SourcePath,

		JobCommand:  req.JobCommand,
		CodeDir:     worker.DefaultJobCodeDir(req.CodeDir),
		JobDir:      worker.DefaultJobDir(req.CodeDir, req.JobDir),
		RunnerImage: req.RunnerImage,
		JobEnvFile:  req.JobEnvFile,
		RunAsUser:   req.RunAsUser,

		RunAsAdministrator: req.RunAsAdministrator,

		ImagePullSecrets: req.ImagePullSecrets,

		QueueName: req.QueueName,
	}

	// Handle CI source fields with defaults if not provided
	if req.CISourceType != "" {
		// Convert CI source type to enum
		var ciSourceType models.SourceType
		switch req.CISourceType {
		case "git":
			ciSourceType = models.SourceTypeGit
		case "copy":
			ciSourceType = models.SourceTypeCopy
		default:
			ciSourceType = models.SourceTypeNone
		}
		job.CISourceType = &ciSourceType

		// Use provided CI source URL or fall back to default
		ciSourceURL := req.CISourceURL
		if ciSourceURL == "" && config.DefaultCiSourceURL != "" {
			ciSourceURL = config.DefaultCiSourceURL
		}
		if ciSourceURL != "" {
			job.CISourceURL = &ciSourceURL
		}

		// Use provided CI source ref or fall back to default
		ciSourceRef := req.CISourceRef
		if ciSourceRef == "" && config.DefaultCiSourceRef != "" {
			ciSourceRef = config.DefaultCiSourceRef
		}
		if ciSourceRef != "" {
			job.CISourceRef = &ciSourceRef
		}
	}

	// Set defaults Note: CodeDir is intentionally not defaulted - if not
	// specified, the container will use its own WORKDIR from the image
	if job.RunnerImage == "" && config.DefaultRunnerImage != "" {
		job.RunnerImage = config.DefaultRunnerImage
	}
	if job.QueueName == "" {
		job.QueueName = "reactorcide-jobs"
	}

	// Set timeout and priority
	if req.TimeoutSeconds != nil {
		job.TimeoutSeconds = *req.TimeoutSeconds
	} else {
		job.TimeoutSeconds = 3600 // 1 hour default
	}

	if req.Priority != nil {
		job.Priority = *req.Priority
	}

	// Convert env vars
	if req.JobEnvVars != nil {
		job.JobEnvVars = make(map[string]interface{})
		for k, v := range req.JobEnvVars {
			job.JobEnvVars[k] = v
		}
	}

	// Characteristics: scalars only, "os" defaults to "linux" when omitted.
	// CreateJob resolves this to a queue UUID (queueResolvingStore) and
	// overwrites job.QueueName with it before submitting.
	chars, err := characteristics.ParseJobCharacteristics(req.Characteristics)
	if err != nil {
		// Wrap store.ErrInvalidInput (not just the raw parse error) so
		// respondWithError's errors.Is sentinel matching maps this to 400,
		// not the 500 default -- see base_handler.go's respondWithError.
		return nil, fmt.Errorf("%w: invalid characteristics: %w", store.ErrInvalidInput, err)
	}
	job.Characteristics = chars

	// Resources: unset fields are left empty so the
	// resource_cpu_request/resource_cpu_limit/resource_memory_limit column
	// defaults apply on insert.
	cpuRequest, cpuLimit, memoryLimit, err := resources.ParseResources(req.Resources)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid resources: %w", store.ErrInvalidInput, err)
	}
	job.ResourceCPURequest = cpuRequest
	job.ResourceCPULimit = cpuLimit
	job.ResourceMemoryLimit = memoryLimit
	storageRequest, storageLimit, err := resources.ParseStorage(req.Resources)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid resources: %w", store.ErrInvalidInput, err)
	}
	job.ResourceStorageRequest = storageRequest
	job.ResourceStorageLimit = storageLimit
	if job.ResourceMemoryScratch, err = resources.ParseMemoryScratch(req.Resources); err != nil {
		return nil, fmt.Errorf("%w: invalid resources: %w", store.ErrInvalidInput, err)
	}

	return job, nil
}

func (h *JobHandler) jobToResponse(job *models.Job) JobResponse {
	// Handle pointer fields for source
	sourceURL := ""
	if job.SourceURL != nil {
		sourceURL = *job.SourceURL
	}
	sourceRef := ""
	if job.SourceRef != nil {
		sourceRef = *job.SourceRef
	}
	sourceType := ""
	if job.SourceType != nil {
		sourceType = string(*job.SourceType)
	}
	sourcePath := ""
	if job.SourcePath != nil {
		sourcePath = *job.SourcePath
	}

	// Handle pointer fields for CI source
	ciSourceType := ""
	if job.CISourceType != nil {
		ciSourceType = string(*job.CISourceType)
	}
	ciSourceURL := ""
	if job.CISourceURL != nil {
		ciSourceURL = *job.CISourceURL
	}
	ciSourceRef := ""
	if job.CISourceRef != nil {
		ciSourceRef = *job.CISourceRef
	}

	response := JobResponse{
		JobID:       job.JobID,
		Name:        job.Name,
		Description: job.Description,
		JobFile:     job.JobFile,
		Status:      job.Status,
		LastError:   job.LastError,
		CreatedAt:   job.CreatedAt,
		UpdatedAt:   job.UpdatedAt,

		FailureClass:  job.FailureClassValue(),
		FailureDetail: job.FailureDetail,
		FailureOwner:  models.FailureOwner(job.FailureClassValue()),
		RetryCount:    job.RetryCount,
		Shifts:        job.Shifts,

		SourceURL:  sourceURL,
		SourceRef:  sourceRef,
		SourceType: sourceType,
		SourcePath: sourcePath,

		CISourceType: ciSourceType,
		CISourceURL:  ciSourceURL,
		CISourceRef:  ciSourceRef,

		CodeDir:            job.CodeDir,
		JobDir:             job.JobDir,
		JobCommand:         job.JobCommand,
		RunnerImage:        job.RunnerImage,
		ImageAlias:         job.ImageAlias,
		ImageDisplay:       imagealias.DisplayJob(job),
		ImageRetryOf:       job.ImageRetryOf,
		JobEnvFile:         job.JobEnvFile,
		RunAsUser:          job.RunAsUser,
		RunAsAdministrator: job.RunAsAdministrator,
		ImagePullSecrets:   job.ImagePullSecrets,
		TimeoutSeconds:     job.TimeoutSeconds,
		Priority:           job.Priority,
		PriorityLane:       job.PriorityLane,
		PriorityReason:     job.PriorityReason,
		QueueName:          job.QueueName,

		SchedulingStartedAt: job.SchedulingStartedAt,
		StartedAt:           job.StartedAt,
		CompletedAt:         job.CompletedAt,
		ExitCode:            job.ExitCode,

		LogsObjectKey:      job.LogsObjectKey,
		ArtifactsObjectKey: job.ArtifactsObjectKey,

		ProjectID:        job.ProjectID,
		ParentJobID:      job.ParentJobID,
		WorkflowID:       job.WorkflowID,
		WorkflowNodeID:   job.WorkflowNodeID,
		WorkflowRunID:    job.WorkflowRunID,
		WorkflowNodeName: job.WorkflowNodeName,
	}
	response.Actor = principals.SummaryFor(nil, job.ActorPrincipalID, job.ActorIdentity)
	response.RefClasses = refclass.ForJob(job)

	// Convert env vars
	if job.JobEnvVars != nil {
		response.JobEnvVars = make(map[string]string)
		for k, v := range job.JobEnvVars {
			if str, ok := v.(string); ok {
				response.JobEnvVars[k] = str
			}
		}
	}

	return response
}

func (h *JobHandler) canUserAccessJob(user *models.User, job *models.Job) bool {
	if user == nil {
		return false
	}
	// Admins can access all jobs
	if h.isAdmin(user) {
		return true
	}

	// Users can access their own jobs
	return job.UserID == user.UserID
}

func (h *JobHandler) canSubjectAccessJob(ctx context.Context, user *models.User, job *models.Job, capability string) bool {
	if principal := checkauth.GetPrincipalFromContext(ctx); principal != nil {
		if principal.CredentialType == "job_token" {
			return false
		}
		if !principal.HasOrganization(job.OwnershipOrgID()) || !principal.HasCapability(capability) {
			return false
		}
		// A delegated user token cannot bypass the user's current roles. The
		// token scope narrows the live user decision; it never replaces it.
		if principal.CredentialType == "user_token" {
			if capability == tokencaps.JobsRead || capability == tokencaps.LogsRead {
				return h.canUserViewJob(ctx, user, job)
			}
			return h.canUserAccessJob(user, job)
		}
		return true
	}
	if capability == tokencaps.JobsRead {
		return h.canUserViewJob(ctx, user, job)
	}
	return h.canUserAccessJob(user, job)
}

// canUserViewJob is canUserAccessJob plus public visibility (additive, read
// endpoints only — see the JobHandler.visibility field doc). h.visibility is
// nil whenever the wired store doesn't support authz role/visibility lookups
// (e.g. the test mocks in job_handler_test.go), so this is exactly
// canUserAccessJob's original owner-or-admin check in that case.
func (h *JobHandler) canUserViewJob(ctx context.Context, user *models.User, job *models.Job) bool {
	if h.canUserAccessJob(user, job) {
		return true
	}
	if h.visibility == nil {
		return false
	}
	visible, err := h.visibility.CanViewJob(ctx, authz.IdentityFromUser(user), job)
	return err == nil && visible
}

// canUserKillJob reports whether user may force-kill job.UserID) or a global
// admin — plain job ownership is NOT by itself sufficient (unlike cancel),
// though in practice a job's creator is also their own org's admin (users act
// as orgs in this schema — see authz.Resolver.IsOrgAdmin's doc comment), so
// the common case of "I killed my own job" still works via that reflexive
// org-admin rule, not via a separate ownership check here.
//
// When h.visibility is nil (the wired store doesn't satisfy authz.RoleStore —
// see the JobHandler.visibility field doc, now logged loudly at construction
// time by roleStoreResolver), this FAILS CLOSED: only the legacy
// isAdmin(user) check (user.Roles contains "admin"/"system_admin") is
// honored. Job ownership alone is deliberately NOT enough to kill in that
// fallback, unlike canUserAccessJob — kill is the one mutation where a
// missing authz resolver must narrow access, not just skip an additive
// widening.
func (h *JobHandler) canUserKillJob(ctx context.Context, user *models.User, job *models.Job) bool {
	if h.visibility == nil {
		return h.isAdmin(user)
	}
	err := h.visibility.RequireOrgAdmin(ctx, authz.IdentityFromUser(user), job.OwnershipOrgID())
	return err == nil
}

func (h *JobHandler) isAdmin(user *models.User) bool {
	for _, role := range user.Roles {
		if role == "admin" || role == "system_admin" {
			return true
		}
	}
	return false
}

func (h *JobHandler) parsePagination(r *http.Request) (limit, offset int) {
	limit = 20 // default
	offset = 0 // default

	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil && l > 0 && l <= 100 {
			limit = l
		}
	}

	if offsetStr := r.URL.Query().Get("offset"); offsetStr != "" {
		if o, err := strconv.Atoi(offsetStr); err == nil && o >= 0 {
			offset = o
		}
	}

	return limit, offset
}

// commonJobQueryFilters parses the filter query parameters ListJobs honors
// regardless of user-scoping policy (status, queue_name, source_type,
// project_id, workflow_id). user_id scoping is decided separately by
// parseFilters/parseFiltersStrict since the two callers apply different
// policies there.
func (h *JobHandler) commonJobQueryFilters(r *http.Request) map[string]interface{} {
	filters := make(map[string]interface{})

	if status := r.URL.Query().Get("status"); status != "" {
		validStatuses := []string{"submitted", "queued", "scheduling", "running", "cancelling", "completed", "failed", "cancelled", "timeout"}
		for _, validStatus := range validStatuses {
			if status == validStatus {
				filters["status"] = status
				break
			}
		}
	}

	if queue := r.URL.Query().Get("queue_name"); queue != "" {
		filters["queue_name"] = queue
	}

	if sourceType := r.URL.Query().Get("source_type"); sourceType != "" {
		if sourceType == "git" || sourceType == "copy" {
			filters["source_type"] = sourceType
		}
	}

	if projectID := r.URL.Query().Get("project_id"); projectID != "" {
		filters["project_id"] = projectID
	}
	if workflowID := r.URL.Query().Get("workflow_id"); workflowID != "" {
		filters["workflow_id"] = workflowID
	}
	// failure_class: one of models.FailureClasses.
	// An unknown value is ignored, as an unknown status is.
	if class := r.URL.Query().Get("failure_class"); models.IsValidFailureClass(class) {
		filters["failure_class"] = class
	}

	return filters
}

// parseFilters builds ListJobs' filter set for the SQL-side-visibility
// primary path (jobsVisibleToStore — see ListJobs). Non-admins are NOT
// restricted to their own jobs here, with or without an explicit ?user_id=:
// the visibility predicate ListJobsVisibleTo evaluates in SQL is the actual
// authorization decision for every row this query can return (own jobs,
// public jobs, and anything the caller has an org-admin/ project-role grant
// on), so leaving user_id unset lets that predicate determine the full
// breadth, and an explicit ?user_id= override is always safe to honor too (it
// can only narrow the visible set further, never widen it). Do not call this
// for a store that lacks jobsVisibleToStore — see parseFiltersStrict for that
// fallback, which forces the pre-authz own-jobs-only scoping instead.
func (h *JobHandler) parseFilters(r *http.Request, user *models.User) map[string]interface{} {
	filters := h.commonJobQueryFilters(r)
	if userID := r.URL.Query().Get("user_id"); userID != "" {
		filters["user_id"] = userID
	}
	return filters
}

// parseFiltersStrict is ListJobs' fallback-path filter builder (store doesn't
// implement jobsVisibleToStore, or h.visibility is nil): non-admins are
// unconditionally restricted to their own jobs at the SQL layer — the
// original pre-authz behavior — since there is no SQL-side (or post-query)
// visibility check backing a wider query in this path. See ListJobs and
// jobsVisibleToStore's doc comment for why this must never be paired with a
// relaxed filter.
func (h *JobHandler) parseFiltersStrict(r *http.Request, user *models.User) map[string]interface{} {
	filters := h.commonJobQueryFilters(r)
	if !h.isAdmin(user) {
		filters["user_id"] = user.UserID
	} else if userID := r.URL.Query().Get("user_id"); userID != "" {
		filters["user_id"] = userID
	}
	return filters
}

// respondNotRetryable answers a refused retry or re-run (a job or a workflow
// in a state that does not allow it) with HTTP 400, the error code
// not_retryable, and the message of jobcontrol.StateError: the states that
// allow it and the current status.
func respondNotRetryable(h *BaseHandler, w http.ResponseWriter, err error) {
	h.respondWithJSON(w, http.StatusBadRequest, ErrorResponse{Error: "not_retryable", Message: err.Error()})
}

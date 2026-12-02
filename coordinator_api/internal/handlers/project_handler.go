package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/audit"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/authz"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/checkauth"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/config"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/tokencaps"
)

// ProjectHandler handles project CRUD operations
type ProjectHandler struct {
	BaseHandler
	store store.Store
}

type projectSecretGrantStore interface {
	CreateSecretGrant(ctx context.Context, grant *models.SecretGrant) error
	ListAllSecretGrants(ctx context.Context) ([]models.SecretGrant, error)
	ListSecretGrants(ctx context.Context, userID string, projectID *string) ([]models.SecretGrant, error)
	GetSecretGrant(ctx context.Context, userID string, projectID *string, ref string) (*models.SecretGrant, error)
	UpdateSecretGrant(ctx context.Context, grant *models.SecretGrant) error
	DeleteSecretGrant(ctx context.Context, userID string, projectID *string, ref string) error
}

type localContextProjectStore interface {
	authz.RoleStore
	GetExecutionProfile(context.Context, string, string) (*models.ExecutionProfile, error)
	GetWorkerClass(context.Context, string, string) (*models.WorkerClass, error)
	ListPoolsForWorkerClass(context.Context, string) ([]models.WorkerPool, error)
}

// LocalContextResponse contains the effective non-secret settings needed for
// local workflow evaluation.
type LocalContextResponse struct {
	ProjectID               string                 `json:"project_id"`
	ProjectName             string                 `json:"project_name"`
	Repository              string                 `json:"repository"`
	DefaultRunnerImage      string                 `json:"default_runner_image"`
	EvalImage               string                 `json:"eval_image"`
	DefaultJobCommand       string                 `json:"default_job_command,omitempty"`
	DefaultTimeoutSeconds   int                    `json:"default_timeout_seconds"`
	CheckoutMode            string                 `json:"checkout_mode,omitempty"`
	DefaultWorkerClass      string                 `json:"default_worker_class"`
	DefaultExecutionProfile string                 `json:"default_execution_profile"`
	RuntimeCapabilities     []string               `json:"runtime_capabilities,omitempty"`
	DenySecrets             bool                   `json:"deny_secrets"`
	SecretPathAllowlist     []string               `json:"secret_path_allowlist,omitempty"`
	ResourceCeilings        map[string]interface{} `json:"resource_ceilings,omitempty"`
	TimeoutCeilingSeconds   *int                   `json:"timeout_ceiling_seconds,omitempty"`
	MayRunAsRoot            bool                   `json:"may_run_as_root"`
	AllowedWorkerClasses    []string               `json:"allowed_worker_classes,omitempty"`
	CacheNamespace          *string                `json:"cache_namespace,omitempty"`
	ArtifactNamespace       *string                `json:"artifact_namespace,omitempty"`
	WorkerPoolIDs           []string               `json:"worker_pool_ids,omitempty"`
	CISourceURL             string                 `json:"ci_source_url,omitempty"`
	CISourceRef             string                 `json:"ci_source_ref,omitempty"`
	SecretReferences        map[string]string      `json:"secret_references,omitempty"`
	SyncedAt                time.Time              `json:"synced_at"`
}

// NewProjectHandler creates a new ProjectHandler
func NewProjectHandler(store store.Store) *ProjectHandler {
	return &ProjectHandler{store: store}
}

// CreateProjectRequest represents the request body for creating a project
type CreateProjectRequest struct {
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	RepoURL      string `json:"repo_url"`
	Organization string `json:"org,omitempty"`

	Enabled           *bool    `json:"enabled,omitempty"`
	TargetBranches    []string `json:"target_branches,omitempty"`
	PushRefs          []string `json:"push_refs,omitempty"`
	AllowedEventTypes []string `json:"allowed_event_types,omitempty"`

	DefaultCISourceType string `json:"default_ci_source_type,omitempty"`
	DefaultCISourceURL  string `json:"default_ci_source_url,omitempty"`
	DefaultCISourceRef  string `json:"default_ci_source_ref,omitempty"`

	DefaultRunnerImage    string `json:"default_runner_image,omitempty"`
	DefaultJobCommand     string `json:"default_job_command,omitempty"`
	DefaultTimeoutSeconds *int   `json:"default_timeout_seconds,omitempty"`
	DefaultQueueName      string `json:"default_queue_name,omitempty"`
	CheckoutMode          string `json:"checkout_mode,omitempty"`

	VCSTokenSecret       string            `json:"vcs_token_secret,omitempty"`
	VCSCredentialSecrets map[string]string `json:"vcs_token_secrets,omitempty"`
	WebhookSecret        string            `json:"webhook_secret,omitempty"`
	WebhookSecrets       map[string]string `json:"webhook_secrets,omitempty"`

	// Event settings, as in UpdateProjectRequest. Absent: inherit the
	// organization value.
	InfraRetries    json.RawMessage `json:"infra_retries,omitempty"`
	EgressControl   *bool           `json:"egress_control,omitempty"`
	DuplicateEvents *string         `json:"duplicate_events,omitempty"`
	DynamicJobs     *string         `json:"dynamic_jobs,omitempty"`
	DraftPRs        *string         `json:"draft_prs,omitempty"`
}

// UpdateProjectRequest represents the request body for updating a project
type UpdateProjectRequest struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
	RepoURL     *string `json:"repo_url,omitempty"`

	Enabled           *bool    `json:"enabled,omitempty"`
	TargetBranches    []string `json:"target_branches,omitempty"`
	PushRefs          []string `json:"push_refs,omitempty"`
	AllowedEventTypes []string `json:"allowed_event_types,omitempty"`

	DefaultCISourceType *string `json:"default_ci_source_type,omitempty"`
	DefaultCISourceURL  *string `json:"default_ci_source_url,omitempty"`
	DefaultCISourceRef  *string `json:"default_ci_source_ref,omitempty"`

	DefaultRunnerImage    *string `json:"default_runner_image,omitempty"`
	DefaultJobCommand     *string `json:"default_job_command,omitempty"`
	DefaultTimeoutSeconds *int    `json:"default_timeout_seconds,omitempty"`
	DefaultQueueName      *string `json:"default_queue_name,omitempty"`
	CheckoutMode          *string `json:"checkout_mode,omitempty"`

	VCSTokenSecret       *string           `json:"vcs_token_secret,omitempty"`
	VCSCredentialSecrets map[string]string `json:"vcs_token_secrets,omitempty"`
	WebhookSecret        *string           `json:"webhook_secret,omitempty"`
	WebhookSecrets       map[string]string `json:"webhook_secrets,omitempty"`

	// InfraRetries overrides the organization infra_retries setting: a
	// number 0-5, or "inherit" (or null) to use the organization value.
	InfraRetries json.RawMessage `json:"infra_retries,omitempty"`

	// EgressControl sends all egress of the project's jobs through the
	// egress proxy (docs/egress-proxy.md).
	EgressControl *bool `json:"egress_control,omitempty"`

	// Event settings: "inherit" uses the organization value.
	DuplicateEvents *string `json:"duplicate_events,omitempty"`
	DynamicJobs     *string `json:"dynamic_jobs,omitempty"`
	DraftPRs        *string `json:"draft_prs,omitempty"`
}

// parseProjectInfraRetries reads UpdateProjectRequest.InfraRetries. It
// returns set=false when the field is absent.
func parseProjectInfraRetries(raw json.RawMessage) (value *int, set bool, err error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return nil, true, nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if text == "inherit" {
			return nil, true, nil
		}
		return nil, false, store.ErrInvalidInput
	}
	var number *int
	if err := json.Unmarshal(raw, &number); err != nil {
		return nil, false, store.ErrInvalidInput
	}
	if number != nil && !models.IsValidInfraRetries(*number) {
		return nil, false, store.ErrInvalidInput
	}
	return number, true, nil
}

// ProjectResponse represents the response body for a project
type ProjectResponse struct {
	ProjectID    string    `json:"project_id"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	UserID       *string   `json:"user_id,omitempty"`
	Organization string    `json:"org"`
	Name         string    `json:"name"`
	Description  string    `json:"description"`
	RepoURL      string    `json:"repo_url"`

	Enabled           bool     `json:"enabled"`
	TargetBranches    []string `json:"target_branches"`
	PushRefs          []string `json:"push_refs"`
	AllowedEventTypes []string `json:"allowed_event_types"`

	DefaultCISourceType string `json:"default_ci_source_type"`
	DefaultCISourceURL  string `json:"default_ci_source_url,omitempty"`
	DefaultCISourceRef  string `json:"default_ci_source_ref"`

	DefaultRunnerImage    string `json:"default_runner_image"`
	DefaultJobCommand     string `json:"default_job_command,omitempty"`
	DefaultTimeoutSeconds int    `json:"default_timeout_seconds"`
	DefaultQueueName      string `json:"default_queue_name"`
	CheckoutMode          string `json:"checkout_mode,omitempty"`

	VCSTokenSecret       string            `json:"vcs_token_secret,omitempty"`
	VCSCredentialSecrets map[string]string `json:"vcs_token_secrets,omitempty"`
	WebhookSecret        string            `json:"webhook_secret,omitempty"`
	WebhookSecrets       map[string]string `json:"webhook_secrets,omitempty"`

	// InfraRetries is the project override; null inherits the
	// organization value.
	InfraRetries *int `json:"infra_retries"`

	EgressControl bool `json:"egress_control"`

	DuplicateEvents string `json:"duplicate_events,omitempty"`
	DynamicJobs     string `json:"dynamic_jobs,omitempty"`
	DraftPRs        string `json:"draft_prs,omitempty"`
}

// ListProjectsResponse represents the response body for listing projects
type ListProjectsResponse struct {
	Projects []ProjectResponse `json:"projects"`
	Total    int               `json:"total"`
	Limit    int               `json:"limit"`
	Offset   int               `json:"offset"`
}

type SecretGrantRequest struct {
	Name              string   `json:"name,omitempty"`
	ProjectID         string   `json:"project_id,omitempty"`
	Project           string   `json:"project,omitempty"`
	SecretPathMatch   string   `json:"secret_path_match,omitempty"`
	SecretPathPattern string   `json:"secret_path_pattern,omitempty"`
	SecretPathPrefix  string   `json:"secret_path_prefix,omitempty"`
	JobNameMatch      string   `json:"job_name_match,omitempty"`
	JobNamePattern    string   `json:"job_name_pattern,omitempty"`
	JobName           string   `json:"job_name,omitempty"`
	Description       string   `json:"description,omitempty"`
	State             string   `json:"state,omitempty"`
	ExecutionProfiles []string `json:"execution_profiles,omitempty"`
	CIOrigins         []string `json:"ci_origins,omitempty"`
	// RefClassesAny and RefClassesNone are ref class conditions
	// (docs/ref-classes.md). nil keeps the stored value on an update; an
	// empty list removes the condition.
	RefClassesAny  []string `json:"ref_classes_any,omitempty"`
	RefClassesNone []string `json:"ref_classes_none,omitempty"`
	// Delivery is "env" or "proxy" (docs/egress-proxy.md). ProxyHosts,
	// ProxyHeader, and ProxyHeaderFormat bind a proxy-delivered secret to
	// hosts and a request header. Omitted keeps the stored values.
	Delivery          string   `json:"delivery,omitempty"`
	ProxyHosts        []string `json:"proxy_hosts,omitempty"`
	ProxyHeader       *string  `json:"proxy_header,omitempty"`
	ProxyHeaderFormat *string  `json:"proxy_header_format,omitempty"`
}

type ListSecretGrantsResponse struct {
	Grants []models.SecretGrant `json:"grants"`
	Total  int                  `json:"total"`
}

type SecretGrantApplyRequest struct {
	DryRun bool                 `json:"dry_run,omitempty"`
	Prune  bool                 `json:"prune,omitempty"`
	Grants []SecretGrantRequest `json:"grants"`
}

type SecretGrantApplyResponse struct {
	DryRun    bool                 `json:"dry_run"`
	Created   []models.SecretGrant `json:"created,omitempty"`
	Updated   []models.SecretGrant `json:"updated,omitempty"`
	Deleted   []models.SecretGrant `json:"deleted,omitempty"`
	Unchanged []models.SecretGrant `json:"unchanged,omitempty"`
}

func projectToResponse(p *models.Project) ProjectResponse {
	return ProjectResponse{
		ProjectID:             p.ProjectID,
		CreatedAt:             p.CreatedAt,
		UpdatedAt:             p.UpdatedAt,
		UserID:                p.UserID,
		Name:                  p.Name,
		Description:           p.Description,
		RepoURL:               p.RepoURL,
		Enabled:               p.Enabled,
		TargetBranches:        p.TargetBranches,
		PushRefs:              p.PushRefs,
		AllowedEventTypes:     p.AllowedEventTypes,
		DefaultCISourceType:   string(p.DefaultCISourceType),
		DefaultCISourceURL:    p.DefaultCISourceURL,
		DefaultCISourceRef:    p.DefaultCISourceRef,
		DefaultRunnerImage:    p.DefaultRunnerImage,
		DefaultJobCommand:     p.DefaultJobCommand,
		DefaultTimeoutSeconds: p.DefaultTimeoutSeconds,
		DefaultQueueName:      p.DefaultQueueName,
		CheckoutMode:          p.CheckoutMode,
		VCSTokenSecret:        p.VCSTokenSecret,
		VCSCredentialSecrets:  jsonbStringMap(p.VCSCredentialSecrets),
		WebhookSecret:         p.WebhookSecret,
		WebhookSecrets:        jsonbStringMap(p.WebhookSecrets),
		InfraRetries:          p.InfraRetries,
		EgressControl:         p.EgressControl,
		DuplicateEvents:       p.DuplicateEvents,
		DynamicJobs:           p.DynamicJobs,
		DraftPRs:              p.DraftPRs,
	}
}

func validatePushRefs(refs []string) error {
	for _, ref := range refs {
		if !strings.HasPrefix(ref, "refs/") || strings.HasSuffix(ref, "/") || strings.ContainsAny(ref, " *?[~^:\\") {
			return fmt.Errorf("%w: push_refs requires exact, fully qualified Git refs", store.ErrInvalidInput)
		}
	}
	return nil
}

// CreateProject handles POST /api/v1/projects
func (h *ProjectHandler) CreateProject(w http.ResponseWriter, r *http.Request) {
	user := checkauth.GetUserFromContext(r.Context())
	principal := checkauth.GetPrincipalFromContext(r.Context())
	if user == nil && principal == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}

	var req CreateProjectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	if req.Name == "" || req.RepoURL == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	project := &models.Project{
		Name:        req.Name,
		Description: req.Description,
		RepoURL:     req.RepoURL,
	}
	if user != nil {
		project.UserID = &user.UserID
	}
	if organizationStore, ok := h.store.(jobOrganizationStore); ok {
		var organization *models.Organization
		var err error
		if req.Organization == "" {
			organization, err = organizationStore.GetDefaultOrganization(r.Context())
		} else {
			organization, err = organizationStore.GetOrganizationByName(r.Context(), req.Organization)
		}
		if err != nil {
			h.respondWithError(w, http.StatusBadRequest, err)
			return
		}
		if organization.Status != models.OrganizationStatusActive {
			h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
			return
		}
		if principal != nil && (!principal.HasOrganization(organization.OrgID) || !principal.HasCapability(tokencaps.ProjectsCreate)) {
			h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
			return
		}
		project.OrgID = organization.OrgID
	} else if user != nil {
		project.OrgID = user.UserID
	}

	if req.Enabled != nil {
		project.Enabled = *req.Enabled
	}
	if req.PushRefs != nil {
		if err := validatePushRefs(req.PushRefs); err != nil {
			h.respondWithError(w, http.StatusBadRequest, err)
			return
		}
		project.PushRefs = req.PushRefs
	}
	if req.TargetBranches != nil {
		project.TargetBranches = req.TargetBranches
	}
	if req.AllowedEventTypes != nil {
		project.AllowedEventTypes = req.AllowedEventTypes
	}
	if req.DefaultCISourceType != "" {
		project.DefaultCISourceType = models.SourceType(req.DefaultCISourceType)
	}
	if req.DefaultCISourceURL != "" {
		project.DefaultCISourceURL = req.DefaultCISourceURL
	}
	if req.DefaultCISourceRef != "" {
		project.DefaultCISourceRef = req.DefaultCISourceRef
	}
	if req.DefaultRunnerImage != "" {
		project.DefaultRunnerImage = req.DefaultRunnerImage
	}
	if req.DefaultJobCommand != "" {
		// Declarative only (plan item G3): the eval command replaces the
		// workflow evaluation, so only a global administrator sets it.
		if !canSetDefaultJobCommand(r.Context(), h.store) {
			h.respondWithJSON(w, http.StatusForbidden, ErrorResponse{Error: "forbidden", Message: defaultJobCommandForbidden})
			return
		}
		project.DefaultJobCommand = req.DefaultJobCommand
	}
	if req.DefaultTimeoutSeconds != nil {
		project.DefaultTimeoutSeconds = *req.DefaultTimeoutSeconds
	}
	if req.DefaultQueueName != "" {
		project.DefaultQueueName = req.DefaultQueueName
	}
	if !models.IsValidCheckoutMode(req.CheckoutMode, true) {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	project.CheckoutMode = req.CheckoutMode
	if req.VCSTokenSecret != "" {
		project.VCSTokenSecret = req.VCSTokenSecret
	}
	if req.VCSCredentialSecrets != nil {
		project.VCSCredentialSecrets = stringMapJSONB(req.VCSCredentialSecrets)
	}
	if req.WebhookSecret != "" {
		project.WebhookSecret = req.WebhookSecret
	}
	if req.WebhookSecrets != nil {
		project.WebhookSecrets = stringMapJSONB(req.WebhookSecrets)
	}
	settings := UpdateProjectRequest{InfraRetries: req.InfraRetries, EgressControl: req.EgressControl,
		DuplicateEvents: req.DuplicateEvents, DynamicJobs: req.DynamicJobs, DraftPRs: req.DraftPRs}
	if err := applyProjectSettingsREST(project, settings); err != nil {
		h.respondWithJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid_input", Message: err.Error()})
		return
	}

	if err := h.store.CreateProject(r.Context(), project); err != nil {
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}
	details := models.JSONB{"name": project.Name}
	for key, value := range projectEventSettingDetails(project, settings) {
		details[key] = value
	}
	audit.Record(r.Context(), h.store, project.OrgID, "project.create", "project", project.ProjectID, details)

	h.respondWithJSON(w, http.StatusCreated, projectToResponse(project))
}

// GetProject handles GET /api/v1/projects/{project_id}
func (h *ProjectHandler) GetProject(w http.ResponseWriter, r *http.Request) {
	user := checkauth.GetUserFromContext(r.Context())
	principal := checkauth.GetPrincipalFromContext(r.Context())
	if user == nil && principal == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}

	projectID := h.getID(r, "project_id")
	if projectID == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	project, err := h.store.GetProjectByID(r.Context(), projectID)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}
	if principal != nil && (!principal.HasCapability(tokencaps.ProjectsRead) || !principal.HasOrganization(project.OrgID)) {
		h.respondWithError(w, 403, store.ErrForbidden)
		return
	}

	h.respondWithJSON(w, http.StatusOK, projectToResponse(project))
}

// GetLocalContext handles GET /api/v1/projects/{project_id}/local-context.
func (h *ProjectHandler) GetLocalContext(w http.ResponseWriter, r *http.Request) {
	projectID := h.getID(r, "project_id")
	if projectID == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	project, err := h.store.GetProjectByID(r.Context(), projectID)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}
	value, ok := h.store.(localContextProjectStore)
	if !ok {
		h.respondWithError(w, http.StatusInternalServerError, errors.New("local context is not supported"))
		return
	}
	allowed, err := canAccessProjectLocalContext(r.Context(), value, project)
	if err != nil {
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}
	if !allowed {
		h.respondWithError(w, http.StatusNotFound, store.ErrNotFound)
		return
	}
	response := LocalContextResponse{
		ProjectID: project.ProjectID, ProjectName: project.Name, Repository: project.RepoURL,
		DefaultRunnerImage: project.DefaultRunnerImage, EvalImage: project.DefaultRunnerImage,
		DefaultJobCommand: project.DefaultJobCommand, DefaultTimeoutSeconds: project.DefaultTimeoutSeconds,
		CheckoutMode: project.CheckoutMode, DefaultWorkerClass: "default", DefaultExecutionProfile: "standard",
		CISourceURL: project.DefaultCISourceURL, CISourceRef: project.DefaultCISourceRef,
		SecretReferences: projectSecretReferences(project), SyncedAt: time.Now().UTC(),
	}
	if response.DefaultRunnerImage == "" {
		response.DefaultRunnerImage = config.DefaultRunnerImage
		response.EvalImage = response.DefaultRunnerImage
	}
	if response.DefaultTimeoutSeconds == 0 {
		response.DefaultTimeoutSeconds = config.DefaultTimeout
	}
	if response.CheckoutMode == "" {
		response.CheckoutMode = config.CheckoutMode
	}
	if response.CISourceURL == "" {
		response.CISourceURL = config.DefaultCiSourceURL
		response.CISourceRef = config.DefaultCiSourceRef
	}
	if profile, profileErr := value.GetExecutionProfile(r.Context(), project.OrgID, response.DefaultExecutionProfile); profileErr == nil {
		response.RuntimeCapabilities = append([]string(nil), profile.RuntimeCapabilities...)
		response.DenySecrets = profile.DenySecrets
		response.SecretPathAllowlist = append([]string(nil), profile.SecretPathAllowlist...)
		response.ResourceCeilings = map[string]interface{}(profile.ResourceCeilings)
		response.TimeoutCeilingSeconds = profile.TimeoutCeilingSeconds
		response.MayRunAsRoot = profile.MayRunAsRoot
		response.AllowedWorkerClasses = append([]string(nil), profile.AllowedWorkerClasses...)
		response.CacheNamespace = profile.CacheNamespace
		response.ArtifactNamespace = profile.ArtifactNamespace
	} else if !errors.Is(profileErr, store.ErrNotFound) {
		h.respondWithError(w, http.StatusInternalServerError, profileErr)
		return
	}
	if class, classErr := value.GetWorkerClass(r.Context(), project.OrgID, response.DefaultWorkerClass); classErr == nil {
		pools, poolsErr := value.ListPoolsForWorkerClass(r.Context(), class.ClassID)
		if poolsErr != nil {
			h.respondWithError(w, http.StatusInternalServerError, poolsErr)
			return
		}
		for _, pool := range pools {
			response.WorkerPoolIDs = append(response.WorkerPoolIDs, pool.PoolID)
		}
	} else if !errors.Is(classErr, store.ErrNotFound) {
		h.respondWithError(w, http.StatusInternalServerError, classErr)
		return
	}
	h.respondWithJSON(w, http.StatusOK, response)
}

func canAccessProjectLocalContext(ctx context.Context, roleStore authz.RoleStore, project *models.Project) (bool, error) {
	principal := checkauth.GetPrincipalFromContext(ctx)
	user := checkauth.GetUserFromContext(ctx)
	if principal != nil {
		if !principal.HasCapability(tokencaps.ProjectsRead) || !principal.HasOrganization(project.OrgID) {
			return false, nil
		}
		if principal.CredentialType != "user_token" {
			return true, nil
		}
	}
	id := authz.IdentityFromPrincipal(principal, user)
	role, err := authz.NewResolver(roleStore).EffectiveRoleForProject(ctx, id, project.ProjectID)
	return role != "", err
}

func projectSecretReferences(project *models.Project) map[string]string {
	refs := map[string]string{}
	if project.VCSTokenSecret != "" {
		refs["vcs"] = project.VCSTokenSecret
	}
	if project.WebhookSecret != "" {
		refs["webhook"] = project.WebhookSecret
	}
	for provider, ref := range jsonbStringMap(project.VCSCredentialSecrets) {
		if ref != "" {
			refs["vcs_"+provider] = ref
		}
	}
	for provider, ref := range jsonbStringMap(project.WebhookSecrets) {
		if ref != "" {
			refs["webhook_"+provider] = ref
		}
	}
	return refs
}

// ListProjects handles GET /api/v1/projects
func (h *ProjectHandler) ListProjects(w http.ResponseWriter, r *http.Request) {
	user := checkauth.GetUserFromContext(r.Context())
	principal := checkauth.GetPrincipalFromContext(r.Context())
	if user == nil && principal == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}
	if principal != nil && !principal.HasCapability(tokencaps.ProjectsRead) {
		h.respondWithError(w, 403, store.ErrForbidden)
		return
	}

	limit := 20
	offset := 0

	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 && l <= 100 {
		limit = l
	}
	if o, err := strconv.Atoi(r.URL.Query().Get("offset")); err == nil && o >= 0 {
		offset = o
	}

	var projects []models.Project
	var err error
	if principal != nil && !principal.AllOrganizations && len(principal.OrganizationIDs) == 1 {
		if scoped, ok := h.store.(interface {
			ListProjectsByOrg(context.Context, string, int, int) ([]models.Project, error)
		}); ok {
			projects, err = scoped.ListProjectsByOrg(r.Context(), principal.OrganizationIDs[0], limit, offset)
		} else {
			projects, err = h.store.ListProjects(r.Context(), limit, offset)
		}
	} else {
		projects, err = h.store.ListProjects(r.Context(), limit, offset)
	}
	if err != nil {
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}

	responses := make([]ProjectResponse, 0, len(projects))
	for i := range projects {
		if principal == nil || (principal.HasCapability(tokencaps.ProjectsRead) && principal.HasOrganization(projects[i].OrgID)) {
			responses = append(responses, projectToResponse(&projects[i]))
		}
	}

	h.respondWithJSON(w, http.StatusOK, ListProjectsResponse{
		Projects: responses,
		Total:    len(responses),
		Limit:    limit,
		Offset:   offset,
	})
}

// UpdateProject handles PUT /api/v1/projects/{project_id}
func (h *ProjectHandler) UpdateProject(w http.ResponseWriter, r *http.Request) {
	user := checkauth.GetUserFromContext(r.Context())
	principal := checkauth.GetPrincipalFromContext(r.Context())
	if user == nil && principal == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}

	projectID := h.getID(r, "project_id")
	if projectID == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	project, err := h.store.GetProjectByID(r.Context(), projectID)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}
	if principal != nil && (!principal.HasCapability(tokencaps.ProjectsManage) || !principal.HasOrganization(project.OrgID)) {
		h.respondWithError(w, 403, store.ErrForbidden)
		return
	}

	var req UpdateProjectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	if req.Name != nil {
		project.Name = *req.Name
	}
	if req.Description != nil {
		project.Description = *req.Description
	}
	if req.RepoURL != nil {
		project.RepoURL = *req.RepoURL
	}
	if req.Enabled != nil {
		project.Enabled = *req.Enabled
	}
	if req.PushRefs != nil {
		roleStore, ok := h.store.(authz.RoleStore)
		if !ok {
			h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
			return
		}
		owner, err := authz.NewResolver(roleStore).IsProjectOwner(r.Context(), authz.IdentityFromPrincipal(principal, user), projectID)
		if err != nil {
			h.respondWithError(w, http.StatusInternalServerError, err)
			return
		}
		if !owner {
			h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
			return
		}
		if err := validatePushRefs(req.PushRefs); err != nil {
			h.respondWithError(w, http.StatusBadRequest, err)
			return
		}
		project.PushRefs = req.PushRefs
	}
	if req.TargetBranches != nil {
		project.TargetBranches = req.TargetBranches
	}
	if req.AllowedEventTypes != nil {
		project.AllowedEventTypes = req.AllowedEventTypes
	}
	if req.DefaultCISourceType != nil {
		project.DefaultCISourceType = models.SourceType(*req.DefaultCISourceType)
	}
	if req.DefaultCISourceURL != nil {
		project.DefaultCISourceURL = *req.DefaultCISourceURL
	}
	if req.DefaultCISourceRef != nil {
		project.DefaultCISourceRef = *req.DefaultCISourceRef
	}
	if req.DefaultRunnerImage != nil {
		project.DefaultRunnerImage = *req.DefaultRunnerImage
	}
	if req.DefaultJobCommand != nil && *req.DefaultJobCommand != project.DefaultJobCommand {
		if !canSetDefaultJobCommand(r.Context(), h.store) {
			h.respondWithJSON(w, http.StatusForbidden, ErrorResponse{Error: "forbidden", Message: defaultJobCommandForbidden})
			return
		}
		project.DefaultJobCommand = *req.DefaultJobCommand
	}
	if req.DefaultTimeoutSeconds != nil {
		project.DefaultTimeoutSeconds = *req.DefaultTimeoutSeconds
	}
	if req.DefaultQueueName != nil {
		project.DefaultQueueName = *req.DefaultQueueName
	}
	if req.CheckoutMode != nil {
		if !models.IsValidCheckoutMode(*req.CheckoutMode, true) {
			h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
			return
		}
		project.CheckoutMode = *req.CheckoutMode
	}
	if req.VCSTokenSecret != nil {
		project.VCSTokenSecret = *req.VCSTokenSecret
	}
	if req.VCSCredentialSecrets != nil {
		project.VCSCredentialSecrets = stringMapJSONB(req.VCSCredentialSecrets)
	}
	if req.WebhookSecret != nil {
		project.WebhookSecret = *req.WebhookSecret
	}
	if req.WebhookSecrets != nil {
		project.WebhookSecrets = stringMapJSONB(req.WebhookSecrets)
	}
	before := *project
	if err := applyProjectSettingsREST(project, req); err != nil {
		h.respondWithJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid_input", Message: err.Error()})
		return
	}

	if err := h.store.UpdateProject(r.Context(), project); err != nil {
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}
	// The event settings change how events of the project run (drafts,
	// duplicates, dynamic jobs, automatic retries, egress). Record each
	// change, as for an organization.
	if changes := projectEventSettingChanges(&before, project, req); len(changes) > 0 {
		audit.Record(r.Context(), h.store, project.OwnershipOrgID(), "project.event_settings", "project", project.ProjectID, changes)
	}

	h.respondWithJSON(w, http.StatusOK, projectToResponse(project))
}

func stringMapJSONB(values map[string]string) models.JSONB {
	result := models.JSONB{}
	for k, v := range values {
		result[k] = v
	}
	return result
}

func jsonbStringMap(values models.JSONB) map[string]string {
	if values == nil {
		return nil
	}
	result := map[string]string{}
	for k, v := range values {
		if s, ok := v.(string); ok {
			result[k] = s
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// DeleteProject handles DELETE /api/v1/projects/{project_id}
func (h *ProjectHandler) DeleteProject(w http.ResponseWriter, r *http.Request) {
	user := checkauth.GetUserFromContext(r.Context())
	principal := checkauth.GetPrincipalFromContext(r.Context())
	if user == nil && principal == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}

	projectID := h.getID(r, "project_id")
	if projectID == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	if principal != nil {
		project, err := h.store.GetProjectByID(r.Context(), projectID)
		if err != nil {
			h.respondWithError(w, 404, err)
			return
		}
		if !principal.HasCapability(tokencaps.ProjectsManage) || !principal.HasOrganization(project.OrgID) {
			h.respondWithError(w, 403, store.ErrForbidden)
			return
		}
	}

	if err := h.store.DeleteProject(r.Context(), projectID); err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *ProjectHandler) ListSecretGrants(w http.ResponseWriter, r *http.Request) {
	callerOwnerID, ok := h.secretGrantCaller(w, r)
	if !ok {
		return
	}
	grantStore, ok := h.store.(projectSecretGrantStore)
	if !ok {
		h.respondWithError(w, http.StatusNotImplemented, errors.New("secret grant store not available"))
		return
	}
	project, ownerID, ok := h.secretGrantProject(w, r, callerOwnerID)
	if !ok {
		return
	}
	grants, err := grantStore.ListSecretGrants(r.Context(), ownerID, &project.ProjectID)
	if err != nil {
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}
	h.respondWithJSON(w, http.StatusOK, ListSecretGrantsResponse{
		Grants: grants,
		Total:  len(grants),
	})
}

func (h *ProjectHandler) CreateSecretGrant(w http.ResponseWriter, r *http.Request) {
	h.createSecretGrantWithScope(w, r, true)
}

func (h *ProjectHandler) GetSecretGrant(w http.ResponseWriter, r *http.Request) {
	callerOwnerID, ok := h.secretGrantCaller(w, r)
	if !ok {
		return
	}
	grantStore, ok := h.store.(projectSecretGrantStore)
	if !ok {
		h.respondWithError(w, http.StatusNotImplemented, errors.New("secret grant store not available"))
		return
	}
	project, ownerID, ok := h.secretGrantProject(w, r, callerOwnerID)
	if !ok {
		return
	}
	ref := h.getID(r, "grant_id")
	if ref == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	grant, err := grantStore.GetSecretGrant(r.Context(), ownerID, &project.ProjectID, ref)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}
	h.respondWithJSON(w, http.StatusOK, grant)
}

func (h *ProjectHandler) UpdateSecretGrant(w http.ResponseWriter, r *http.Request) {
	callerOwnerID, ok := h.secretGrantCaller(w, r)
	if !ok {
		return
	}
	grantStore, ok := h.store.(projectSecretGrantStore)
	if !ok {
		h.respondWithError(w, http.StatusNotImplemented, errors.New("secret grant store not available"))
		return
	}
	project, ownerID, ok := h.secretGrantProject(w, r, callerOwnerID)
	if !ok {
		return
	}
	ref := h.getID(r, "grant_id")
	if ref == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	var req SecretGrantRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	grant, err := grantStore.GetSecretGrant(r.Context(), ownerID, &project.ProjectID, ref)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}
	if err := applySecretGrantRequest(grant, req); err != nil {
		h.respondWithError(w, http.StatusBadRequest, err)
		return
	}
	if err := grantStore.UpdateSecretGrant(r.Context(), grant); err != nil {
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}
	h.respondWithJSON(w, http.StatusOK, grant)
}

func (h *ProjectHandler) DeleteSecretGrant(w http.ResponseWriter, r *http.Request) {
	callerOwnerID, ok := h.secretGrantCaller(w, r)
	if !ok {
		return
	}
	grantStore, ok := h.store.(projectSecretGrantStore)
	if !ok {
		h.respondWithError(w, http.StatusNotImplemented, errors.New("secret grant store not available"))
		return
	}
	project, ownerID, ok := h.secretGrantProject(w, r, callerOwnerID)
	if !ok {
		return
	}
	grantID := h.getID(r, "grant_id")
	if grantID == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	if err := grantStore.DeleteSecretGrant(r.Context(), ownerID, &project.ProjectID, grantID); err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *ProjectHandler) projectAndOwner(w http.ResponseWriter, r *http.Request, fallbackUserID string) (*models.Project, string, bool) {
	projectID := h.getID(r, "project_id")
	if projectID == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return nil, "", false
	}
	project, err := h.store.GetProjectByID(r.Context(), projectID)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return nil, "", false
	}
	ownerID := fallbackUserID
	if project.UserID != nil && *project.UserID != "" {
		ownerID = *project.UserID
	}
	return project, ownerID, true
}

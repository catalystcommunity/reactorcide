package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/checkauth"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/secrets"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/tokencaps"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ProjectMockStore implements store.Store for project handler testing
type ProjectMockStore struct {
	CreateProjectFunc       func(ctx context.Context, project *models.Project) error
	GetProjectByIDFunc      func(ctx context.Context, projectID string) (*models.Project, error)
	UpdateProjectFunc       func(ctx context.Context, project *models.Project) error
	DeleteProjectFunc       func(ctx context.Context, projectID string) error
	ListProjectsFunc        func(ctx context.Context, limit, offset int) ([]models.Project, error)
	CreateSecretGrantFunc   func(ctx context.Context, grant *models.SecretGrant) error
	ListAllSecretGrantsFunc func(ctx context.Context) ([]models.SecretGrant, error)
	ListSecretGrantsFunc    func(ctx context.Context, userID string, projectID *string) ([]models.SecretGrant, error)
	GetSecretGrantFunc      func(ctx context.Context, userID string, projectID *string, ref string) (*models.SecretGrant, error)
	UpdateSecretGrantFunc   func(ctx context.Context, grant *models.SecretGrant) error
	DeleteSecretGrantFunc   func(ctx context.Context, userID string, projectID *string, ref string) error
	RoleAssignments         []models.RoleAssignment
	JobSecretGrants         []models.SecretGrant

	CreateProjectCalls     []models.Project
	GetProjectByIDCalls    []string
	UpdateProjectCalls     []models.Project
	DeleteProjectCalls     []string
	ListProjectsCalls      []struct{ Limit, Offset int }
	CreateSecretGrantCalls []models.SecretGrant
	UpdateSecretGrantCalls []models.SecretGrant
	DeleteSecretGrantCalls []struct {
		UserID    string
		ProjectID *string
		Ref       string
	}
	AuditEvents []models.AuditEvent
}

func (m *ProjectMockStore) CreateProject(ctx context.Context, project *models.Project) error {
	m.CreateProjectCalls = append(m.CreateProjectCalls, *project)
	if m.CreateProjectFunc != nil {
		return m.CreateProjectFunc(ctx, project)
	}
	if project.ProjectID == "" {
		project.ProjectID = uuid.New().String()
	}
	project.CreatedAt = time.Now().UTC()
	project.UpdatedAt = time.Now().UTC()
	return nil
}

func (m *ProjectMockStore) GetProjectByID(ctx context.Context, projectID string) (*models.Project, error) {
	m.GetProjectByIDCalls = append(m.GetProjectByIDCalls, projectID)
	if m.GetProjectByIDFunc != nil {
		return m.GetProjectByIDFunc(ctx, projectID)
	}
	return nil, store.ErrNotFound
}

func (m *ProjectMockStore) GetProjectByRepoURL(ctx context.Context, repoURL string) (*models.Project, error) {
	return nil, store.ErrNotFound
}

func (m *ProjectMockStore) UpdateProject(ctx context.Context, project *models.Project) error {
	m.UpdateProjectCalls = append(m.UpdateProjectCalls, *project)
	if m.UpdateProjectFunc != nil {
		return m.UpdateProjectFunc(ctx, project)
	}
	return nil
}

func (m *ProjectMockStore) DeleteProject(ctx context.Context, projectID string) error {
	m.DeleteProjectCalls = append(m.DeleteProjectCalls, projectID)
	if m.DeleteProjectFunc != nil {
		return m.DeleteProjectFunc(ctx, projectID)
	}
	return nil
}

func (m *ProjectMockStore) ListProjects(ctx context.Context, limit, offset int) ([]models.Project, error) {
	m.ListProjectsCalls = append(m.ListProjectsCalls, struct{ Limit, Offset int }{limit, offset})
	if m.ListProjectsFunc != nil {
		return m.ListProjectsFunc(ctx, limit, offset)
	}
	return []models.Project{}, nil
}

func (m *ProjectMockStore) CreateSecretGrant(ctx context.Context, grant *models.SecretGrant) error {
	m.CreateSecretGrantCalls = append(m.CreateSecretGrantCalls, *grant)
	if m.CreateSecretGrantFunc != nil {
		return m.CreateSecretGrantFunc(ctx, grant)
	}
	return nil
}

func (m *ProjectMockStore) ListSecretGrants(ctx context.Context, userID string, projectID *string) ([]models.SecretGrant, error) {
	if m.ListSecretGrantsFunc != nil {
		return m.ListSecretGrantsFunc(ctx, userID, projectID)
	}
	return nil, nil
}

func (m *ProjectMockStore) ListAllSecretGrants(ctx context.Context) ([]models.SecretGrant, error) {
	if m.ListAllSecretGrantsFunc != nil {
		return m.ListAllSecretGrantsFunc(ctx)
	}
	return nil, nil
}

func (m *ProjectMockStore) GetSecretGrant(ctx context.Context, userID string, projectID *string, ref string) (*models.SecretGrant, error) {
	if m.GetSecretGrantFunc != nil {
		return m.GetSecretGrantFunc(ctx, userID, projectID, ref)
	}
	return nil, store.ErrNotFound
}

func (m *ProjectMockStore) UpdateSecretGrant(ctx context.Context, grant *models.SecretGrant) error {
	m.UpdateSecretGrantCalls = append(m.UpdateSecretGrantCalls, *grant)
	if m.UpdateSecretGrantFunc != nil {
		return m.UpdateSecretGrantFunc(ctx, grant)
	}
	return nil
}

func (m *ProjectMockStore) DeleteSecretGrant(ctx context.Context, userID string, projectID *string, ref string) error {
	m.DeleteSecretGrantCalls = append(m.DeleteSecretGrantCalls, struct {
		UserID    string
		ProjectID *string
		Ref       string
	}{UserID: userID, ProjectID: projectID, Ref: ref})
	if m.DeleteSecretGrantFunc != nil {
		return m.DeleteSecretGrantFunc(ctx, userID, projectID, ref)
	}
	return nil
}

func (m *ProjectMockStore) AppendAuditEvent(_ context.Context, event *models.AuditEvent) error {
	m.AuditEvents = append(m.AuditEvents, *event)
	return nil
}

// Stub implementations for remaining store.Store interface methods
func (m *ProjectMockStore) Initialize() (func(), error)                             { return nil, nil }
func (m *ProjectMockStore) EnsureDefaultUser() error                                { return nil }
func (m *ProjectMockStore) EnsureDefaultQueue(ctx context.Context) error            { return nil }
func (m *ProjectMockStore) CreateUser(ctx context.Context, user *models.User) error { return nil }
func (m *ProjectMockStore) GetUserByID(ctx context.Context, userID string) (*models.User, error) {
	return nil, nil
}
func (m *ProjectMockStore) ListGroupsForUser(context.Context, string) ([]models.Group, error) {
	return nil, nil
}
func (m *ProjectMockStore) ListRoleAssignmentsForPrincipal(context.Context, string, []string) ([]models.RoleAssignment, error) {
	return append([]models.RoleAssignment(nil), m.RoleAssignments...), nil
}
func (m *ProjectMockStore) ListSecretGrantsForJob(context.Context, string, *string, string) ([]models.SecretGrant, error) {
	return append([]models.SecretGrant(nil), m.JobSecretGrants...), nil
}
func (m *ProjectMockStore) GetExecutionProfile(context.Context, string, string) (*models.ExecutionProfile, error) {
	ceiling := 120
	return &models.ExecutionProfile{Name: "standard", RuntimeCapabilities: []string{"builder"}, TimeoutCeilingSeconds: &ceiling, ResourceCeilings: models.JSONB{"cpu_limit": "2"}}, nil
}
func (m *ProjectMockStore) GetWorkerClass(context.Context, string, string) (*models.WorkerClass, error) {
	return &models.WorkerClass{ClassID: "class-1", Name: "default"}, nil
}
func (m *ProjectMockStore) ListPoolsForWorkerClass(context.Context, string) ([]models.WorkerPool, error) {
	return []models.WorkerPool{{PoolID: "pool-1"}}, nil
}
func (m *ProjectMockStore) CreateJob(ctx context.Context, job *models.Job) error { return nil }
func (m *ProjectMockStore) GetJobByID(ctx context.Context, jobID string) (*models.Job, error) {
	return nil, nil
}
func (m *ProjectMockStore) UpdateJob(ctx context.Context, job *models.Job) error { return nil }
func (m *ProjectMockStore) DeleteJob(ctx context.Context, jobID string) error    { return nil }
func (m *ProjectMockStore) ListJobs(ctx context.Context, filters map[string]interface{}, limit, offset int) ([]models.Job, error) {
	return nil, nil
}
func (m *ProjectMockStore) GetJobsByUser(ctx context.Context, userID string, limit, offset int) ([]models.Job, error) {
	return nil, nil
}
func (m *ProjectMockStore) ListJobsForPRCommit(ctx context.Context, repo string, prNumber int, commitSHA string) ([]models.Job, error) {
	return nil, nil
}
func (m *ProjectMockStore) ListJobsForPR(ctx context.Context, repo string, prNumber int) ([]models.Job, error) {
	return nil, nil
}
func (m *ProjectMockStore) ForPRCommit(ctx context.Context, repo string, prNumber int, commitSHA string, fn func(ctx context.Context) error) error {
	return fn(ctx)
}
func (m *ProjectMockStore) IsPRMerged(ctx context.Context, repo string, prNumber int) (bool, error) {
	return false, nil
}
func (m *ProjectMockStore) MarkPRMerged(ctx context.Context, repo string, prNumber int) error {
	return nil
}
func (m *ProjectMockStore) ValidateAPIToken(ctx context.Context, token string) (*models.APIToken, *models.User, error) {
	return nil, nil, nil
}
func (m *ProjectMockStore) CreateAPIToken(ctx context.Context, token *models.APIToken) error {
	return nil
}
func (m *ProjectMockStore) UpdateTokenLastUsed(ctx context.Context, tokenID string, lastUsed time.Time) error {
	return nil
}
func (m *ProjectMockStore) GetAPITokensByUser(ctx context.Context, userID string) ([]models.APIToken, error) {
	return nil, nil
}
func (m *ProjectMockStore) DeleteAPIToken(ctx context.Context, tokenID string) error { return nil }

// helper to create a test project
func testProject(id string) *models.Project {
	return &models.Project{
		ProjectID:             id,
		CreatedAt:             time.Now().UTC(),
		UpdatedAt:             time.Now().UTC(),
		Name:                  "test-project",
		Description:           "A test project",
		RepoURL:               "github.com/org/repo",
		Enabled:               true,
		TargetBranches:        []string{"main"},
		AllowedEventTypes:     []string{"push", "pull_request"},
		DefaultCISourceType:   models.SourceTypeGit,
		DefaultCISourceRef:    "main",
		DefaultRunnerImage:    "alpine:latest",
		DefaultTimeoutSeconds: 3600,
		DefaultQueueName:      "reactorcide-jobs",
	}
}

// helper to set user context on a request
func withUser(r *http.Request) *http.Request {
	user := &models.User{UserID: "test-user-id"}
	ctx := checkauth.SetUserContext(r.Context(), user)
	return r.WithContext(ctx)
}

func TestListGlobalSecretGrantsReturnsAllTokenAccessibleScopes(t *testing.T) {
	projectID := "project-1"
	mockStore := &ProjectMockStore{
		ListAllSecretGrantsFunc: func(context.Context) ([]models.SecretGrant, error) {
			return []models.SecretGrant{
				{Name: "org-global", UserID: "org-1"},
				{Name: "project", UserID: "org-1", ProjectID: &projectID},
				{Name: "hidden", UserID: "org-2"},
			}, nil
		},
	}
	caps, err := tokencaps.New(tokencaps.SecretsManage)
	require.NoError(t, err)
	principal := &checkauth.Principal{CredentialType: "service_token", OrganizationIDs: []string{"org-1"}, Capabilities: caps}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/secret-grants", nil)
	req = req.WithContext(checkauth.SetPrincipalContext(req.Context(), principal))
	w := httptest.NewRecorder()

	NewProjectHandler(mockStore).ListGlobalSecretGrants(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var response ListSecretGrantsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Len(t, response.Grants, 2)
	assert.Equal(t, "org-global", response.Grants[0].Name)
	assert.Equal(t, "project", response.Grants[1].Name)
}

func TestListGlobalSecretGrantsIntersectsUserTokenWithLiveRole(t *testing.T) {
	projectID := "project-1"
	mockStore := &ProjectMockStore{
		ListAllSecretGrantsFunc: func(context.Context) ([]models.SecretGrant, error) {
			return []models.SecretGrant{
				{Name: "organization", UserID: "org-1"},
				{Name: "owned-project", UserID: "org-1", ProjectID: &projectID},
			}, nil
		},
		RoleAssignments: []models.RoleAssignment{{
			PrincipalType: models.PrincipalTypeUser,
			PrincipalID:   "user-1",
			ScopeType:     models.ScopeTypeProject,
			ScopeID:       &projectID,
			Role:          models.RoleOwner,
		}},
	}
	caps, err := tokencaps.New(tokencaps.SecretsManage)
	require.NoError(t, err)
	principal := &checkauth.Principal{CredentialType: "user_token", UserID: "user-1", OrganizationIDs: []string{"org-1"}, Capabilities: caps}
	user := &models.User{UserID: "user-1"}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/secret-grants", nil)
	ctx := checkauth.SetPrincipalContext(req.Context(), principal)
	ctx = checkauth.SetUserContext(ctx, user)
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()

	NewProjectHandler(mockStore).ListGlobalSecretGrants(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var response ListSecretGrantsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Len(t, response.Grants, 1)
	assert.Equal(t, "owned-project", response.Grants[0].Name)
}

func TestListGlobalSecretGrantsFiltersOrganizationWideScope(t *testing.T) {
	projectID := "project-1"
	mockStore := &ProjectMockStore{
		ListAllSecretGrantsFunc: func(context.Context) ([]models.SecretGrant, error) {
			return []models.SecretGrant{
				{Name: "org-global", UserID: "org-1"},
				{Name: "project", UserID: "org-1", ProjectID: &projectID},
			}, nil
		},
	}
	caps, err := tokencaps.New(tokencaps.SecretsManage)
	require.NoError(t, err)
	principal := &checkauth.Principal{CredentialType: "service_token", OrganizationIDs: []string{"org-1"}, Capabilities: caps}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/secret-grants?scope=global", nil)
	req = req.WithContext(checkauth.SetPrincipalContext(req.Context(), principal))
	w := httptest.NewRecorder()

	NewProjectHandler(mockStore).ListGlobalSecretGrants(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var response ListSecretGrantsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Len(t, response.Grants, 1)
	assert.Equal(t, "org-global", response.Grants[0].Name)
}

func TestListGlobalSecretGrantsRequiresManageCapability(t *testing.T) {
	mockStore := &ProjectMockStore{}
	principal := &checkauth.Principal{CredentialType: "service_token", OrganizationIDs: []string{"org-1"}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/secret-grants", nil)
	req = req.WithContext(checkauth.SetPrincipalContext(req.Context(), principal))
	w := httptest.NewRecorder()

	NewProjectHandler(mockStore).ListGlobalSecretGrants(w, req)

	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestListGlobalSecretGrantsRejectsConflictingFilters(t *testing.T) {
	caps, err := tokencaps.New(tokencaps.SecretsManage)
	require.NoError(t, err)
	principal := &checkauth.Principal{CredentialType: "service_token", OrganizationIDs: []string{"org-1"}, Capabilities: caps}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/secret-grants?project=project-1&scope=global", nil)
	req = req.WithContext(checkauth.SetPrincipalContext(req.Context(), principal))
	w := httptest.NewRecorder()

	NewProjectHandler(&ProjectMockStore{}).ListGlobalSecretGrants(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// helper to set project_id in context
func withProjectID(r *http.Request, id string) *http.Request {
	ctx := context.WithValue(r.Context(), GetContextKey("project_id"), id)
	return r.WithContext(ctx)
}

func TestProjectHandler_CreateProject(t *testing.T) {
	tests := []struct {
		name           string
		request        CreateProjectRequest
		setupMock      func(*ProjectMockStore)
		withAuth       bool
		expectedStatus int
		checkResponse  func(*testing.T, *httptest.ResponseRecorder)
	}{
		{
			name: "success",
			request: CreateProjectRequest{
				Name:    "my-project",
				RepoURL: "github.com/org/repo",
			},
			withAuth:       true,
			expectedStatus: http.StatusCreated,
			checkResponse: func(t *testing.T, w *httptest.ResponseRecorder) {
				var resp ProjectResponse
				require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
				assert.Equal(t, "my-project", resp.Name)
				assert.Equal(t, "github.com/org/repo", resp.RepoURL)
				assert.NotEmpty(t, resp.ProjectID)
			},
		},
		{
			name: "success with all fields",
			request: CreateProjectRequest{
				Name:                  "full-project",
				Description:           "Full description",
				RepoURL:               "github.com/org/full-repo",
				Enabled:               boolPtr(false),
				TargetBranches:        []string{"main", "develop"},
				AllowedEventTypes:     []string{"push"},
				DefaultCISourceType:   "git",
				DefaultCISourceURL:    "github.com/org/ci",
				DefaultCISourceRef:    "v1",
				DefaultRunnerImage:    "custom:latest",
				DefaultTimeoutSeconds: intPtr(1800),
				DefaultQueueName:      "custom-queue",
				CheckoutMode:          "shared",
			},
			withAuth:       true,
			expectedStatus: http.StatusCreated,
			checkResponse: func(t *testing.T, w *httptest.ResponseRecorder) {
				var resp ProjectResponse
				require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
				assert.Equal(t, "full-project", resp.Name)
				assert.Equal(t, false, resp.Enabled)
				assert.Equal(t, []string{"main", "develop"}, resp.TargetBranches)
				assert.Equal(t, "custom:latest", resp.DefaultRunnerImage)
				assert.Equal(t, 1800, resp.DefaultTimeoutSeconds)
				assert.Equal(t, "shared", resp.CheckoutMode)
			},
		},
		{
			name: "invalid checkout mode",
			request: CreateProjectRequest{
				Name: "invalid-checkout", RepoURL: "github.com/org/invalid-checkout", CheckoutMode: "custom",
			},
			withAuth: true, expectedStatus: http.StatusBadRequest,
		},
		{
			name: "missing name",
			request: CreateProjectRequest{
				RepoURL: "github.com/org/repo",
			},
			withAuth:       true,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "missing repo_url",
			request: CreateProjectRequest{
				Name: "my-project",
			},
			withAuth:       true,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "store conflict error",
			request: CreateProjectRequest{
				Name:    "duplicate",
				RepoURL: "github.com/org/dup",
			},
			setupMock: func(m *ProjectMockStore) {
				m.CreateProjectFunc = func(ctx context.Context, project *models.Project) error {
					return store.ErrAlreadyExists
				}
			},
			withAuth:       true,
			expectedStatus: http.StatusConflict,
		},
		{
			name: "no auth",
			request: CreateProjectRequest{
				Name:    "my-project",
				RepoURL: "github.com/org/repo",
			},
			withAuth:       false,
			expectedStatus: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := &ProjectMockStore{}
			if tt.setupMock != nil {
				tt.setupMock(mockStore)
			}
			handler := NewProjectHandler(mockStore)

			body, err := json.Marshal(tt.request)
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPost, "/api/v1/projects", bytes.NewReader(body))
			if tt.withAuth {
				req = withUser(req)
			}

			w := httptest.NewRecorder()
			handler.CreateProject(w, req)

			assert.Equal(t, tt.expectedStatus, w.Code)
			if tt.checkResponse != nil {
				tt.checkResponse(t, w)
			}
		})
	}
}

func TestProjectHandler_GetProject(t *testing.T) {
	projectID := uuid.New().String()
	project := testProject(projectID)

	tests := []struct {
		name           string
		projectID      string
		setupMock      func(*ProjectMockStore)
		withAuth       bool
		expectedStatus int
		checkResponse  func(*testing.T, *httptest.ResponseRecorder)
	}{
		{
			name:      "success",
			projectID: projectID,
			setupMock: func(m *ProjectMockStore) {
				m.GetProjectByIDFunc = func(ctx context.Context, id string) (*models.Project, error) {
					return project, nil
				}
			},
			withAuth:       true,
			expectedStatus: http.StatusOK,
			checkResponse: func(t *testing.T, w *httptest.ResponseRecorder) {
				var resp ProjectResponse
				require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
				assert.Equal(t, projectID, resp.ProjectID)
				assert.Equal(t, "test-project", resp.Name)
			},
		},
		{
			name:           "not found",
			projectID:      uuid.New().String(),
			withAuth:       true,
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "missing project_id",
			projectID:      "",
			withAuth:       true,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "no auth",
			projectID:      projectID,
			withAuth:       false,
			expectedStatus: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := &ProjectMockStore{}
			if tt.setupMock != nil {
				tt.setupMock(mockStore)
			}
			handler := NewProjectHandler(mockStore)

			req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+tt.projectID, nil)
			if tt.withAuth {
				req = withUser(req)
			}
			if tt.projectID != "" {
				req = withProjectID(req, tt.projectID)
			}

			w := httptest.NewRecorder()
			handler.GetProject(w, req)

			assert.Equal(t, tt.expectedStatus, w.Code)
			if tt.checkResponse != nil {
				tt.checkResponse(t, w)
			}
		})
	}
}

func TestProjectHandler_ListProjects(t *testing.T) {
	projects := []models.Project{
		*testProject(uuid.New().String()),
		*testProject(uuid.New().String()),
	}
	projects[1].Name = "second-project"

	tests := []struct {
		name           string
		queryParams    string
		setupMock      func(*ProjectMockStore)
		withAuth       bool
		expectedStatus int
		checkResponse  func(*testing.T, *httptest.ResponseRecorder)
	}{
		{
			name: "success with defaults",
			setupMock: func(m *ProjectMockStore) {
				m.ListProjectsFunc = func(ctx context.Context, limit, offset int) ([]models.Project, error) {
					assert.Equal(t, 20, limit)
					assert.Equal(t, 0, offset)
					return projects, nil
				}
			},
			withAuth:       true,
			expectedStatus: http.StatusOK,
			checkResponse: func(t *testing.T, w *httptest.ResponseRecorder) {
				var resp ListProjectsResponse
				require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
				assert.Len(t, resp.Projects, 2)
				assert.Equal(t, 20, resp.Limit)
				assert.Equal(t, 0, resp.Offset)
			},
		},
		{
			name:        "custom limit and offset",
			queryParams: "limit=5&offset=10",
			setupMock: func(m *ProjectMockStore) {
				m.ListProjectsFunc = func(ctx context.Context, limit, offset int) ([]models.Project, error) {
					assert.Equal(t, 5, limit)
					assert.Equal(t, 10, offset)
					return []models.Project{}, nil
				}
			},
			withAuth:       true,
			expectedStatus: http.StatusOK,
			checkResponse: func(t *testing.T, w *httptest.ResponseRecorder) {
				var resp ListProjectsResponse
				require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
				assert.Equal(t, 5, resp.Limit)
				assert.Equal(t, 10, resp.Offset)
			},
		},
		{
			name:        "limit capped at 100",
			queryParams: "limit=200",
			setupMock: func(m *ProjectMockStore) {
				m.ListProjectsFunc = func(ctx context.Context, limit, offset int) ([]models.Project, error) {
					assert.Equal(t, 20, limit) // invalid value, falls back to default
					return []models.Project{}, nil
				}
			},
			withAuth:       true,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "no auth",
			withAuth:       false,
			expectedStatus: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := &ProjectMockStore{}
			if tt.setupMock != nil {
				tt.setupMock(mockStore)
			}
			handler := NewProjectHandler(mockStore)

			url := "/api/v1/projects"
			if tt.queryParams != "" {
				url += "?" + tt.queryParams
			}
			req := httptest.NewRequest(http.MethodGet, url, nil)
			if tt.withAuth {
				req = withUser(req)
			}

			w := httptest.NewRecorder()
			handler.ListProjects(w, req)

			assert.Equal(t, tt.expectedStatus, w.Code)
			if tt.checkResponse != nil {
				tt.checkResponse(t, w)
			}
		})
	}
}

func TestProjectHandler_UpdateProject(t *testing.T) {
	projectID := uuid.New().String()
	project := testProject(projectID)

	tests := []struct {
		name           string
		projectID      string
		request        UpdateProjectRequest
		setupMock      func(*ProjectMockStore)
		withAuth       bool
		expectedStatus int
		checkResponse  func(*testing.T, *httptest.ResponseRecorder)
	}{
		{
			name:      "success partial update",
			projectID: projectID,
			request: UpdateProjectRequest{
				Name:        strPtr("updated-name"),
				Description: strPtr("updated description"),
			},
			setupMock: func(m *ProjectMockStore) {
				m.GetProjectByIDFunc = func(ctx context.Context, id string) (*models.Project, error) {
					p := *project // copy
					return &p, nil
				}
			},
			withAuth:       true,
			expectedStatus: http.StatusOK,
			checkResponse: func(t *testing.T, w *httptest.ResponseRecorder) {
				var resp ProjectResponse
				require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
				assert.Equal(t, "updated-name", resp.Name)
				assert.Equal(t, "updated description", resp.Description)
				// Unchanged fields should remain
				assert.Equal(t, "github.com/org/repo", resp.RepoURL)
			},
		},
		{
			name:      "success update enabled",
			projectID: projectID,
			request: UpdateProjectRequest{
				Enabled: boolPtr(false),
			},
			setupMock: func(m *ProjectMockStore) {
				m.GetProjectByIDFunc = func(ctx context.Context, id string) (*models.Project, error) {
					p := *project
					return &p, nil
				}
			},
			withAuth:       true,
			expectedStatus: http.StatusOK,
			checkResponse: func(t *testing.T, w *httptest.ResponseRecorder) {
				var resp ProjectResponse
				require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
				assert.Equal(t, false, resp.Enabled)
			},
		},
		{
			name:           "not found",
			projectID:      uuid.New().String(),
			request:        UpdateProjectRequest{Name: strPtr("x")},
			withAuth:       true,
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "missing project_id",
			projectID:      "",
			request:        UpdateProjectRequest{Name: strPtr("x")},
			withAuth:       true,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "no auth",
			projectID:      projectID,
			request:        UpdateProjectRequest{Name: strPtr("x")},
			withAuth:       false,
			expectedStatus: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := &ProjectMockStore{}
			if tt.setupMock != nil {
				tt.setupMock(mockStore)
			}
			handler := NewProjectHandler(mockStore)

			body, err := json.Marshal(tt.request)
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+tt.projectID, bytes.NewReader(body))
			if tt.withAuth {
				req = withUser(req)
			}
			if tt.projectID != "" {
				req = withProjectID(req, tt.projectID)
			}

			w := httptest.NewRecorder()
			handler.UpdateProject(w, req)

			assert.Equal(t, tt.expectedStatus, w.Code)
			if tt.checkResponse != nil {
				tt.checkResponse(t, w)
			}
		})
	}
}

func TestProjectHandler_DeleteProject(t *testing.T) {
	projectID := uuid.New().String()

	tests := []struct {
		name           string
		projectID      string
		setupMock      func(*ProjectMockStore)
		withAuth       bool
		expectedStatus int
	}{
		{
			name:           "success",
			projectID:      projectID,
			withAuth:       true,
			expectedStatus: http.StatusNoContent,
		},
		{
			name:      "not found",
			projectID: uuid.New().String(),
			setupMock: func(m *ProjectMockStore) {
				m.DeleteProjectFunc = func(ctx context.Context, id string) error {
					return store.ErrNotFound
				}
			},
			withAuth:       true,
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "missing project_id",
			projectID:      "",
			withAuth:       true,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "no auth",
			projectID:      projectID,
			withAuth:       false,
			expectedStatus: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := &ProjectMockStore{}
			if tt.setupMock != nil {
				tt.setupMock(mockStore)
			}
			handler := NewProjectHandler(mockStore)

			req := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/"+tt.projectID, nil)
			if tt.withAuth {
				req = withUser(req)
			}
			if tt.projectID != "" {
				req = withProjectID(req, tt.projectID)
			}

			w := httptest.NewRecorder()
			handler.DeleteProject(w, req)

			assert.Equal(t, tt.expectedStatus, w.Code)
		})
	}
}

func TestProjectPushRefsRequireOwner(t *testing.T) {
	project := testProject(uuid.NewString())
	project.OrgID = "test-user-id"
	mock := &ProjectMockStore{GetProjectByIDFunc: func(context.Context, string) (*models.Project, error) { p := *project; return &p, nil }}
	handler := NewProjectHandler(mock)
	update := func(body string) *httptest.ResponseRecorder {
		req := withProjectID(withUser(httptest.NewRequest(http.MethodPut, "/", strings.NewReader(body))), project.ProjectID)
		w := httptest.NewRecorder()
		handler.UpdateProject(w, req)
		return w
	}
	w := update(`{"push_refs":["refs/heads/main"]}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, mock.UpdateProjectCalls, 1)
	require.Equal(t, []string{"refs/heads/main"}, []string(mock.UpdateProjectCalls[0].PushRefs))
	require.Equal(t, http.StatusBadRequest, update(`{"push_refs":["main"]}`).Code)
	require.Equal(t, http.StatusOK, update(`{"push_refs":[]}`).Code)
	require.Empty(t, mock.UpdateProjectCalls[1].PushRefs)
	project.OrgID = "another-org"
	require.Equal(t, http.StatusForbidden, update(`{"push_refs":[]}`).Code)
	require.Len(t, mock.UpdateProjectCalls, 2)
}

func TestProjectHandler_ApplySecretGrants_DryRunPrune(t *testing.T) {
	projectID := uuid.New().String()
	ownerID := "test-user-id"
	oldGrant := models.SecretGrant{
		GrantID:           uuid.New().String(),
		Name:              "old-grant",
		UserID:            ownerID,
		ProjectID:         &projectID,
		SecretPathMatch:   models.SecretGrantMatchPrefix,
		SecretPathPattern: "old/path",
		JobNameMatch:      models.SecretGrantMatchAny,
	}
	mockStore := &ProjectMockStore{
		GetProjectByIDFunc: func(ctx context.Context, id string) (*models.Project, error) {
			require.Equal(t, projectID, id)
			p := testProject(projectID)
			p.UserID = &ownerID
			return p, nil
		},
		GetSecretGrantFunc: func(ctx context.Context, userID string, gotProjectID *string, ref string) (*models.SecretGrant, error) {
			require.Equal(t, ownerID, userID)
			require.NotNil(t, gotProjectID)
			require.Equal(t, projectID, *gotProjectID)
			if ref == oldGrant.Name {
				return &oldGrant, nil
			}
			return nil, store.ErrNotFound
		},
		ListSecretGrantsFunc: func(ctx context.Context, userID string, gotProjectID *string) ([]models.SecretGrant, error) {
			require.Equal(t, ownerID, userID)
			require.NotNil(t, gotProjectID)
			require.Equal(t, projectID, *gotProjectID)
			return []models.SecretGrant{oldGrant}, nil
		},
	}
	handler := NewProjectHandler(mockStore)
	body := SecretGrantApplyRequest{
		DryRun: true,
		Prune:  true,
		Grants: []SecretGrantRequest{{
			Name:              "new-grant",
			ProjectID:         projectID,
			SecretPathMatch:   models.SecretGrantMatchGlob,
			SecretPathPattern: "new/*",
			JobNameMatch:      models.SecretGrantMatchPrefix,
			JobNamePattern:    "github.com/org/repo:",
			Description:       "test grant",
			ExecutionProfiles: []string{"standard"},
			CIOrigins:         []string{"base"},
		}},
	}
	data, err := json.Marshal(body)
	require.NoError(t, err)
	req := withUser(httptest.NewRequest(http.MethodPost, "/api/v1/secret-grants/apply", bytes.NewReader(data)))

	w := httptest.NewRecorder()
	handler.ApplySecretGrants(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp SecretGrantApplyResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	require.True(t, resp.DryRun)
	require.Len(t, resp.Created, 1)
	require.Equal(t, "new-grant", resp.Created[0].Name)
	require.Equal(t, []string{"standard"}, []string(resp.Created[0].ExecutionProfiles))
	require.Equal(t, []string{"base"}, []string(resp.Created[0].CIOrigins))
	require.Len(t, resp.Deleted, 1)
	require.Equal(t, "old-grant", resp.Deleted[0].Name)
	require.Empty(t, mockStore.CreateSecretGrantCalls)
	require.Empty(t, mockStore.DeleteSecretGrantCalls)
}

func TestApplySecretGrantRequestRejectsUnknownCIOrigin(t *testing.T) {
	grant := &models.SecretGrant{}
	err := applySecretGrantRequest(grant, SecretGrantRequest{
		Name: "invalid-origin", SecretPathPattern: "path", CIOrigins: []string{"branch"},
	})
	require.EqualError(t, err, `invalid ci_origin "branch"`)
}

func TestApplySecretGrantRequestCanClearSelectors(t *testing.T) {
	grant := &models.SecretGrant{
		ExecutionProfiles: []string{"standard"}, CIOrigins: []string{"base"},
	}
	err := applySecretGrantRequest(grant, SecretGrantRequest{
		Name: "clear-selectors", SecretPathPattern: "path",
		ExecutionProfiles: []string{}, CIOrigins: []string{},
	})
	require.NoError(t, err)
	require.Empty(t, grant.ExecutionProfiles)
	require.Empty(t, grant.CIOrigins)
}

func TestProjectHandler_CreateGlobalSecretGrant_UsesBodyProjectScope(t *testing.T) {
	projectID := uuid.New().String()
	ownerID := "test-user-id"
	mockStore := &ProjectMockStore{
		GetProjectByIDFunc: func(ctx context.Context, id string) (*models.Project, error) {
			require.Equal(t, projectID, id)
			p := testProject(projectID)
			p.UserID = &ownerID
			return p, nil
		},
	}
	handler := NewProjectHandler(mockStore)
	body := SecretGrantRequest{
		Name:              "project-grant",
		ProjectID:         projectID,
		SecretPathMatch:   models.SecretGrantMatchPrefix,
		SecretPathPattern: "project/path",
		JobNameMatch:      models.SecretGrantMatchAny,
	}
	data, err := json.Marshal(body)
	require.NoError(t, err)
	req := withUser(httptest.NewRequest(http.MethodPost, "/api/v1/secret-grants", bytes.NewReader(data)))

	w := httptest.NewRecorder()
	handler.CreateGlobalSecretGrant(w, req)

	require.Equal(t, http.StatusCreated, w.Code)
	require.Len(t, mockStore.CreateSecretGrantCalls, 1)
	grant := mockStore.CreateSecretGrantCalls[0]
	require.Equal(t, "project-grant", grant.Name)
	require.NotNil(t, grant.ProjectID)
	require.Equal(t, projectID, *grant.ProjectID)
}

func TestProjectHandler_GetLocalContextUsesEffectiveProjectSettings(t *testing.T) {
	projectID := uuid.New().String()
	ownerID := "test-user-id"
	mockStore := &ProjectMockStore{GetProjectByIDFunc: func(context.Context, string) (*models.Project, error) {
		project := testProject(projectID)
		project.UserID = &ownerID
		project.OrgID = ownerID
		project.DefaultJobCommand = "make test"
		project.CheckoutMode = models.CheckoutModeShared
		project.VCSTokenSecret = "project/vcs:token"
		return project, nil
	}}
	handler := NewProjectHandler(mockStore)
	req := withProjectID(withUser(httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+projectID+"/local-context", nil)), projectID)
	w := httptest.NewRecorder()
	handler.GetLocalContext(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var response LocalContextResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
	require.Equal(t, projectID, response.ProjectID)
	require.Equal(t, "make test", response.DefaultJobCommand)
	require.Equal(t, models.CheckoutModeShared, response.CheckoutMode)
	require.Equal(t, []string{"builder"}, response.RuntimeCapabilities)
	require.Equal(t, []string{"pool-1"}, response.WorkerPoolIDs)
	require.Equal(t, "project/vcs:token", response.SecretReferences["vcs"])
}

func TestProjectHandler_GetLocalContextHidesAnotherProject(t *testing.T) {
	projectID := uuid.New().String()
	ownerID := "another-user"
	mockStore := &ProjectMockStore{GetProjectByIDFunc: func(context.Context, string) (*models.Project, error) {
		project := testProject(projectID)
		project.UserID = &ownerID
		project.OrgID = ownerID
		return project, nil
	}}
	handler := NewProjectHandler(mockStore)
	req := withProjectID(withUser(httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+projectID+"/local-context", nil)), projectID)
	w := httptest.NewRecorder()
	handler.GetLocalContext(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestProjectScopedSecretBatchRejectsAnotherProject(t *testing.T) {
	projectID := uuid.New().String()
	ownerID := "another-user"
	mockStore := &ProjectMockStore{GetProjectByIDFunc: func(context.Context, string) (*models.Project, error) {
		project := testProject(projectID)
		project.UserID = &ownerID
		project.OrgID = ownerID
		return project, nil
	}}
	handler := &SecretsHandler{store: mockStore}
	req := withUser(httptest.NewRequest(http.MethodPost, "/api/v1/secrets/batch/get", nil))
	selection := LocalContextSecretSelection{Path: "private/path", Key: "token", JobName: "build"}
	_, _, err := handler.batchGetProvider(req, &BatchGetRequest{ProjectID: projectID, Refs: []secrets.SecretRef{{Path: selection.Path, Key: selection.Key}}, Selections: []LocalContextSecretSelection{selection}})
	require.True(t, errors.Is(err, store.ErrForbidden), "error = %v", err)
}

func TestProjectScopedSecretBatchRejectsProjectMember(t *testing.T) {
	projectID := uuid.New().String()
	ownerID := "project-owner"
	mockStore := &ProjectMockStore{GetProjectByIDFunc: func(context.Context, string) (*models.Project, error) {
		project := testProject(projectID)
		project.UserID = &ownerID
		project.OrgID = ownerID
		return project, nil
	}}
	mockStore.RoleAssignments = []models.RoleAssignment{{
		PrincipalType: models.PrincipalTypeUser,
		PrincipalID:   "test-user-id",
		ScopeType:     models.ScopeTypeProject,
		ScopeID:       &projectID,
		Role:          models.RoleMember,
	}}
	mockStore.JobSecretGrants = []models.SecretGrant{{
		SecretPathMatch:   models.SecretGrantMatchExact,
		SecretPathPattern: "private/path",
		JobNameMatch:      models.SecretGrantMatchExact,
		JobNamePattern:    "deploy",
	}}
	handler := &SecretsHandler{store: mockStore}
	req := withUser(httptest.NewRequest(http.MethodPost, "/api/v1/secrets/batch/get", nil))
	selection := LocalContextSecretSelection{Path: "private/path", Key: "token", JobName: "deploy"}
	_, _, err := handler.batchGetProvider(req, &BatchGetRequest{ProjectID: projectID, Refs: []secrets.SecretRef{{Path: selection.Path, Key: selection.Key}}, Selections: []LocalContextSecretSelection{selection}})
	require.ErrorIs(t, err, store.ErrForbidden)
}

func TestProjectScopedSecretBatchAuditContainsReferencesNotValues(t *testing.T) {
	mockStore := &ProjectMockStore{}
	project := testProject(uuid.New().String())
	refs := []secrets.SecretRef{{Path: "project/build", Key: "token"}}
	recordLocalContextSecretBatchRead(context.Background(), mockStore, project, refs)
	require.Len(t, mockStore.AuditEvents, 1)
	event := mockStore.AuditEvents[0]
	require.Equal(t, "local_context.secret_batch_read", event.Action)
	require.Equal(t, []string{"project/build:token"}, event.Details["references"])
	require.NotContains(t, event.Details, "values")
}

// helper functions
func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }

// intPtr is defined in job_handler_test.go

func serviceTokenRequest(t *testing.T, method, target string, body []byte, orgID string, capabilities ...string) *http.Request {
	t.Helper()
	caps, err := tokencaps.New(capabilities...)
	require.NoError(t, err)
	principal := &checkauth.Principal{CredentialType: "service_token", OwnerOrgID: orgID, OrganizationIDs: []string{orgID}, Capabilities: caps}
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	return req.WithContext(checkauth.SetPrincipalContext(req.Context(), principal))
}

func secretGrantApplyBody(t *testing.T, projectID string) []byte {
	t.Helper()
	data, err := json.Marshal(SecretGrantApplyRequest{Grants: []SecretGrantRequest{{
		Name: "deploy", ProjectID: projectID,
		SecretPathMatch: models.SecretGrantMatchExact, SecretPathPattern: "app/k8s",
		JobNameMatch: models.SecretGrantMatchAny,
	}}})
	require.NoError(t, err)
	return data
}

// An organization service token has no user. Apply must accept it when it can
// manage secrets in the project's organization (it was refused with 401).
func TestApplySecretGrantsAcceptsOrganizationServiceToken(t *testing.T) {
	projectID := uuid.New().String()
	mockStore := &ProjectMockStore{
		GetProjectByIDFunc: func(context.Context, string) (*models.Project, error) {
			p := testProject(projectID)
			p.OrgID = "org-1"
			return p, nil
		},
		GetSecretGrantFunc: func(context.Context, string, *string, string) (*models.SecretGrant, error) {
			return nil, store.ErrNotFound
		},
	}
	req := serviceTokenRequest(t, http.MethodPost, "/api/v1/secret-grants/apply", secretGrantApplyBody(t, projectID), "org-1", tokencaps.SecretsManage)
	w := httptest.NewRecorder()

	NewProjectHandler(mockStore).ApplySecretGrants(w, req)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, mockStore.CreateSecretGrantCalls, 1)
	require.Equal(t, "org-1", mockStore.CreateSecretGrantCalls[0].UserID)
}

func TestApplySecretGrantsRefusesTokenOfOtherOrganization(t *testing.T) {
	projectID := uuid.New().String()
	mockStore := &ProjectMockStore{
		GetProjectByIDFunc: func(context.Context, string) (*models.Project, error) {
			p := testProject(projectID)
			p.OrgID = "org-1"
			return p, nil
		},
	}
	req := serviceTokenRequest(t, http.MethodPost, "/api/v1/secret-grants/apply", secretGrantApplyBody(t, projectID), "org-2", tokencaps.SecretsManage)
	w := httptest.NewRecorder()

	NewProjectHandler(mockStore).ApplySecretGrants(w, req)

	require.Equal(t, http.StatusForbidden, w.Code)
	require.Empty(t, mockStore.CreateSecretGrantCalls)
}

func TestApplySecretGrantsRefusesTokenWithoutManageCapability(t *testing.T) {
	projectID := uuid.New().String()
	mockStore := &ProjectMockStore{
		GetProjectByIDFunc: func(context.Context, string) (*models.Project, error) {
			p := testProject(projectID)
			p.OrgID = "org-1"
			return p, nil
		},
	}
	req := serviceTokenRequest(t, http.MethodPost, "/api/v1/secret-grants/apply", secretGrantApplyBody(t, projectID), "org-1")
	w := httptest.NewRecorder()

	NewProjectHandler(mockStore).ApplySecretGrants(w, req)

	require.Equal(t, http.StatusForbidden, w.Code)
	require.Empty(t, mockStore.CreateSecretGrantCalls)
}

// A user who does not own the project cannot write its grants through either
// route (both only checked that a user was present).
func TestSecretGrantWritesRefuseUserWithoutProjectAccess(t *testing.T) {
	projectID := uuid.New().String()
	otherOwner := "someone-else"
	newStore := func() *ProjectMockStore {
		return &ProjectMockStore{GetProjectByIDFunc: func(context.Context, string) (*models.Project, error) {
			p := testProject(projectID)
			p.UserID = &otherOwner
			p.OrgID = otherOwner
			return p, nil
		}}
	}
	grantBody, err := json.Marshal(SecretGrantRequest{
		Name: "steal", ProjectID: projectID,
		SecretPathMatch: models.SecretGrantMatchPrefix, SecretPathPattern: "",
		JobNameMatch: models.SecretGrantMatchAny,
	})
	require.NoError(t, err)

	t.Run("apply", func(t *testing.T) {
		mockStore := newStore()
		req := withUser(httptest.NewRequest(http.MethodPost, "/api/v1/secret-grants/apply", bytes.NewReader(secretGrantApplyBody(t, projectID))))
		w := httptest.NewRecorder()
		NewProjectHandler(mockStore).ApplySecretGrants(w, req)
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Empty(t, mockStore.CreateSecretGrantCalls)
	})
	t.Run("global create", func(t *testing.T) {
		mockStore := newStore()
		req := withUser(httptest.NewRequest(http.MethodPost, "/api/v1/secret-grants", bytes.NewReader(grantBody)))
		w := httptest.NewRecorder()
		NewProjectHandler(mockStore).CreateGlobalSecretGrant(w, req)
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Empty(t, mockStore.CreateSecretGrantCalls)
	})
	t.Run("project create", func(t *testing.T) {
		mockStore := newStore()
		req := withProjectID(withUser(httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+projectID+"/secret-grants", bytes.NewReader(grantBody))), projectID)
		w := httptest.NewRecorder()
		NewProjectHandler(mockStore).CreateSecretGrant(w, req)
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Empty(t, mockStore.CreateSecretGrantCalls)
	})
	t.Run("project list", func(t *testing.T) {
		mockStore := newStore()
		req := withProjectID(withUser(httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+projectID+"/secret-grants", nil)), projectID)
		w := httptest.NewRecorder()
		NewProjectHandler(mockStore).ListSecretGrants(w, req)
		require.Equal(t, http.StatusForbidden, w.Code)
	})
}

// The admin token has no user and no owning organization. It can apply
// project grants; the grant belongs to the project's owner.
func TestApplySecretGrantsAcceptsAdminToken(t *testing.T) {
	projectID := uuid.New().String()
	mockStore := &ProjectMockStore{
		GetProjectByIDFunc: func(context.Context, string) (*models.Project, error) {
			p := testProject(projectID)
			p.OrgID = "org-1"
			return p, nil
		},
		GetSecretGrantFunc: func(context.Context, string, *string, string) (*models.SecretGrant, error) {
			return nil, store.ErrNotFound
		},
	}
	principal := &checkauth.Principal{CredentialType: "instance_token", AllOrganizations: true, AllCapabilities: true}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/secret-grants/apply", bytes.NewReader(secretGrantApplyBody(t, projectID)))
	req = req.WithContext(checkauth.SetPrincipalContext(req.Context(), principal))
	w := httptest.NewRecorder()

	NewProjectHandler(mockStore).ApplySecretGrants(w, req)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, mockStore.CreateSecretGrantCalls, 1)
	require.Equal(t, "org-1", mockStore.CreateSecretGrantCalls[0].UserID)
}

// defaultOrgProjectStore is a ProjectMockStore with a default organization.
type defaultOrgProjectStore struct {
	*ProjectMockStore
	defaultOrgID string
}

func (s *defaultOrgProjectStore) GetDefaultOrganization(context.Context) (*models.Organization, error) {
	if s.defaultOrgID == "" {
		return nil, store.ErrNotFound
	}
	return &models.Organization{OrgID: s.defaultOrgID}, nil
}

func orgWideGrantApplyBody(t *testing.T) []byte {
	t.Helper()
	data, err := json.Marshal(SecretGrantApplyRequest{Grants: []SecretGrantRequest{{
		Name: "org-deploy", SecretPathMatch: models.SecretGrantMatchExact, SecretPathPattern: "app/k8s",
		JobNameMatch: models.SecretGrantMatchAny,
	}}})
	require.NoError(t, err)
	return data
}

// The admin token belongs to no organization. An organization-wide grant from
// it goes to the default organization of the instance.
func TestApplyOrgWideSecretGrantWithAdminTokenUsesDefaultOrganization(t *testing.T) {
	mockStore := &defaultOrgProjectStore{ProjectMockStore: &ProjectMockStore{
		GetSecretGrantFunc: func(context.Context, string, *string, string) (*models.SecretGrant, error) {
			return nil, store.ErrNotFound
		},
	}, defaultOrgID: "default-org"}
	principal := &checkauth.Principal{CredentialType: "instance_token", AllOrganizations: true, AllCapabilities: true}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/secret-grants/apply", bytes.NewReader(orgWideGrantApplyBody(t)))
	req = req.WithContext(checkauth.SetPrincipalContext(req.Context(), principal))
	w := httptest.NewRecorder()

	NewProjectHandler(mockStore).ApplySecretGrants(w, req)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, mockStore.CreateSecretGrantCalls, 1)
	require.Equal(t, "default-org", mockStore.CreateSecretGrantCalls[0].UserID)
	require.Nil(t, mockStore.CreateSecretGrantCalls[0].ProjectID)
}

// With no default organization the request still needs a project.
func TestApplyOrgWideSecretGrantWithAdminTokenNeedsDefaultOrganization(t *testing.T) {
	mockStore := &defaultOrgProjectStore{ProjectMockStore: &ProjectMockStore{}}
	principal := &checkauth.Principal{CredentialType: "instance_token", AllOrganizations: true, AllCapabilities: true}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/secret-grants/apply", bytes.NewReader(orgWideGrantApplyBody(t)))
	req = req.WithContext(checkauth.SetPrincipalContext(req.Context(), principal))
	w := httptest.NewRecorder()

	NewProjectHandler(mockStore).ApplySecretGrants(w, req)

	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "no default organization")
	require.Empty(t, mockStore.CreateSecretGrantCalls)
}

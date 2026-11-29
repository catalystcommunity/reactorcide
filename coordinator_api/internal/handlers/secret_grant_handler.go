package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	pathmatch "path"
	"regexp"
	"slices"
	"strings"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/authz"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/checkauth"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/egress"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/refclass"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/tokencaps"
)

func (h *ProjectHandler) ListGlobalSecretGrants(w http.ResponseWriter, r *http.Request) {
	user := checkauth.GetUserFromContext(r.Context())
	principal := checkauth.GetPrincipalFromContext(r.Context())
	if user == nil && principal == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}
	if principal != nil && (principal.CredentialType == "job_token" || !principal.HasCapability(tokencaps.SecretsManage)) {
		h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
		return
	}
	grantStore, ok := h.store.(projectSecretGrantStore)
	if !ok {
		h.respondWithError(w, http.StatusNotImplemented, errors.New("secret grant store not available"))
		return
	}
	projectRef := strings.TrimSpace(r.URL.Query().Get("project_id"))
	if projectRef == "" {
		projectRef = strings.TrimSpace(r.URL.Query().Get("project"))
	}
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	if (scope != "" && scope != "global") || (projectRef != "" && scope != "") {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	var grants []models.SecretGrant
	var err error
	if projectRef != "" {
		project, resolveErr := h.resolveSecretGrantProject(r, projectRef)
		if resolveErr != nil {
			h.respondWithError(w, http.StatusNotFound, resolveErr)
			return
		}
		allowed, authErr := h.canManageSecretGrantScope(r, project.OwnershipOrgID(), &project.ProjectID)
		if authErr != nil {
			h.respondWithError(w, http.StatusInternalServerError, authErr)
			return
		}
		if !allowed {
			h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
			return
		}
		grants, err = grantStore.ListSecretGrants(r.Context(), project.OwnershipOrgID(), &project.ProjectID)
	} else {
		grants, err = grantStore.ListAllSecretGrants(r.Context())
		if err == nil {
			visible := make([]models.SecretGrant, 0, len(grants))
			accessByScope := map[string]bool{}
			for i := range grants {
				if scope == "global" && grants[i].ProjectID != nil {
					continue
				}
				scopeKey := grants[i].UserID + "\x00"
				if grants[i].ProjectID != nil {
					scopeKey += *grants[i].ProjectID
				}
				allowed, checked := accessByScope[scopeKey]
				if !checked {
					var authErr error
					allowed, authErr = h.canManageSecretGrantScope(r, grants[i].UserID, grants[i].ProjectID)
					if authErr != nil {
						h.respondWithError(w, http.StatusInternalServerError, authErr)
						return
					}
					accessByScope[scopeKey] = allowed
				}
				if allowed {
					visible = append(visible, grants[i])
				}
			}
			grants = visible
		}
	}
	if err != nil {
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}
	h.respondWithJSON(w, http.StatusOK, ListSecretGrantsResponse{Grants: grants, Total: len(grants)})
}

func (h *ProjectHandler) canManageSecretGrantScope(r *http.Request, orgID string, projectID *string) (bool, error) {
	principal := checkauth.GetPrincipalFromContext(r.Context())
	user := checkauth.GetUserFromContext(r.Context())
	if principal != nil {
		if !principal.HasCapability(tokencaps.SecretsManage) || !principal.HasOrganization(orgID) {
			return false, nil
		}
		if principal.CredentialType == "instance_token" || principal.CredentialType == "service_token" {
			return true, nil
		}
		if principal.CredentialType != "user_token" {
			return false, nil
		}
	}
	if user == nil || !user.IsActive() {
		return false, nil
	}
	if user.UserID == orgID {
		return true, nil
	}
	roleStore, ok := h.store.(authz.RoleStore)
	if !ok {
		return false, nil
	}
	identity := authz.IdentityFromPrincipal(principal, user)
	resolver := authz.NewResolver(roleStore)
	if projectID != nil && *projectID != "" {
		return resolver.IsProjectOwner(r.Context(), identity, *projectID)
	}
	return resolver.IsOrgAdmin(r.Context(), identity, orgID)
}

func (h *ProjectHandler) CreateGlobalSecretGrant(w http.ResponseWriter, r *http.Request) {
	h.createSecretGrantWithScope(w, r, false)
}

func (h *ProjectHandler) GetGlobalSecretGrant(w http.ResponseWriter, r *http.Request) {
	h.getSecretGrantWithScope(w, r, false)
}

func (h *ProjectHandler) UpdateGlobalSecretGrant(w http.ResponseWriter, r *http.Request) {
	h.updateSecretGrantWithScope(w, r, false)
}

func (h *ProjectHandler) DeleteGlobalSecretGrant(w http.ResponseWriter, r *http.Request) {
	h.deleteSecretGrantWithScope(w, r, false)
}

func (h *ProjectHandler) ApplySecretGrants(w http.ResponseWriter, r *http.Request) {
	callerOwnerID, ok := h.secretGrantCaller(w, r)
	if !ok {
		return
	}
	grantStore, ok := h.store.(projectSecretGrantStore)
	if !ok {
		h.respondWithError(w, http.StatusNotImplemented, errors.New("secret grant store not available"))
		return
	}
	var req SecretGrantApplyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}

	resp := SecretGrantApplyResponse{DryRun: req.DryRun}
	seenByScope := map[string]map[string]bool{}
	for _, item := range req.Grants {
		ownerID, projectID, ok := h.secretGrantScopeFromRequest(w, r, callerOwnerID, item)
		if !ok {
			return
		}
		scopeKey := secretGrantScopeKey(ownerID, projectID)
		if seenByScope[scopeKey] == nil {
			seenByScope[scopeKey] = map[string]bool{}
		}
		if item.Name == "" {
			h.respondWithError(w, http.StatusBadRequest, fmt.Errorf("secret grant name is required"))
			return
		}
		seenByScope[scopeKey][item.Name] = true

		existing, err := grantStore.GetSecretGrant(r.Context(), ownerID, projectID, item.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			h.respondWithError(w, http.StatusInternalServerError, err)
			return
		}
		if strings.EqualFold(item.State, "absent") {
			if existing == nil {
				continue
			}
			resp.Deleted = append(resp.Deleted, *existing)
			if !req.DryRun {
				if err := grantStore.DeleteSecretGrant(r.Context(), ownerID, projectID, item.Name); err != nil {
					h.respondWithError(w, http.StatusInternalServerError, err)
					return
				}
			}
			continue
		}

		desired := &models.SecretGrant{UserID: ownerID, ProjectID: projectID}
		if existing != nil {
			*desired = *existing
		}
		if err := applySecretGrantRequest(desired, item); err != nil {
			h.respondWithError(w, http.StatusBadRequest, err)
			return
		}
		desired.UserID = ownerID
		desired.ProjectID = projectID

		if existing == nil {
			resp.Created = append(resp.Created, *desired)
			if !req.DryRun {
				if err := grantStore.CreateSecretGrant(r.Context(), desired); err != nil {
					h.respondWithError(w, http.StatusInternalServerError, err)
					return
				}
			}
			continue
		}
		if secretGrantEquivalent(*existing, *desired) {
			resp.Unchanged = append(resp.Unchanged, *existing)
			continue
		}
		resp.Updated = append(resp.Updated, *desired)
		if !req.DryRun {
			if err := grantStore.UpdateSecretGrant(r.Context(), desired); err != nil {
				h.respondWithError(w, http.StatusInternalServerError, err)
				return
			}
		}
	}

	if req.Prune {
		for scopeKey, desiredNames := range seenByScope {
			ownerID, projectID := parseSecretGrantScopeKey(scopeKey)
			current, err := grantStore.ListSecretGrants(r.Context(), ownerID, projectID)
			if err != nil {
				h.respondWithError(w, http.StatusInternalServerError, err)
				return
			}
			for _, grant := range current {
				if desiredNames[grant.Name] {
					continue
				}
				resp.Deleted = append(resp.Deleted, grant)
				if !req.DryRun {
					if err := grantStore.DeleteSecretGrant(r.Context(), ownerID, projectID, grant.Name); err != nil {
						h.respondWithError(w, http.StatusInternalServerError, err)
						return
					}
				}
			}
		}
	}

	h.respondWithJSON(w, http.StatusOK, resp)
}

// secretGrantCaller returns the owner of an organization-wide grant made by
// the caller: the user of a user credential, or the owning organization of a
// token that has no user (an organization service token). A global token
// (the admin token) has no owner; it is accepted with an empty owner, and a
// project grant then belongs to the owner of the project. It refuses a
// request that has no user and no token.
func (h *ProjectHandler) secretGrantCaller(w http.ResponseWriter, r *http.Request) (string, bool) {
	if user := checkauth.GetUserFromContext(r.Context()); user != nil {
		return user.UserID, true
	}
	if principal := checkauth.GetPrincipalFromContext(r.Context()); principal != nil {
		return principal.OwnerOrgID, true
	}
	h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
	return "", false
}

// authorizeSecretGrantScope refuses the request with 403 unless the caller
// can manage grants in the scope. Every grant read and write goes through it.
func (h *ProjectHandler) authorizeSecretGrantScope(w http.ResponseWriter, r *http.Request, orgID string, projectID *string) bool {
	allowed, err := h.canManageSecretGrantScope(r, orgID, projectID)
	if err != nil {
		h.respondWithError(w, http.StatusInternalServerError, err)
		return false
	}
	if !allowed {
		h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
		return false
	}
	return true
}

// secretGrantProject resolves the project of a project route and authorizes
// the caller for grants in it.
func (h *ProjectHandler) secretGrantProject(w http.ResponseWriter, r *http.Request, fallbackOwnerID string) (*models.Project, string, bool) {
	project, _, ok := h.projectAndOwner(w, r, fallbackOwnerID)
	if !ok {
		return nil, "", false
	}
	if !h.authorizeSecretGrantScope(w, r, project.OwnershipOrgID(), &project.ProjectID) {
		return nil, "", false
	}
	return project, secretGrantProjectOwner(project, fallbackOwnerID), true
}

// secretGrantProjectOwner is the owner column of a grant of project: the
// project's user, else the caller's owner, else (a global token) the
// project's organization.
func secretGrantProjectOwner(project *models.Project, fallbackOwnerID string) string {
	if project.UserID != nil && *project.UserID != "" {
		return *project.UserID
	}
	if fallbackOwnerID != "" {
		return fallbackOwnerID
	}
	return project.OwnershipOrgID()
}

func (h *ProjectHandler) createSecretGrantWithScope(w http.ResponseWriter, r *http.Request, projectRoute bool) {
	callerOwnerID, ok := h.secretGrantCaller(w, r)
	if !ok {
		return
	}
	grantStore, ok := h.store.(projectSecretGrantStore)
	if !ok {
		h.respondWithError(w, http.StatusNotImplemented, errors.New("secret grant store not available"))
		return
	}
	var req SecretGrantRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	if !projectRoute {
		if req.ProjectID == "" {
			req.ProjectID = r.URL.Query().Get("project_id")
		}
		if req.Project == "" {
			req.Project = r.URL.Query().Get("project")
		}
	}
	var ownerID string
	var projectID *string
	var scopeOK bool
	if projectRoute {
		ownerID, projectID, scopeOK = h.secretGrantScope(w, r, callerOwnerID, projectRoute)
	} else {
		ownerID, projectID, scopeOK = h.secretGrantScopeFromRequest(w, r, callerOwnerID, req)
	}
	if !scopeOK {
		return
	}
	grant := &models.SecretGrant{UserID: ownerID, ProjectID: projectID}
	if err := applySecretGrantRequest(grant, req); err != nil {
		h.respondWithError(w, http.StatusBadRequest, err)
		return
	}
	if err := grantStore.CreateSecretGrant(r.Context(), grant); err != nil {
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}
	h.respondWithJSON(w, http.StatusCreated, grant)
}

func (h *ProjectHandler) getSecretGrantWithScope(w http.ResponseWriter, r *http.Request, projectRoute bool) {
	callerOwnerID, ok := h.secretGrantCaller(w, r)
	if !ok {
		return
	}
	grantStore, ok := h.store.(projectSecretGrantStore)
	if !ok {
		h.respondWithError(w, http.StatusNotImplemented, errors.New("secret grant store not available"))
		return
	}
	ownerID, projectID, ok := h.secretGrantScope(w, r, callerOwnerID, projectRoute)
	if !ok {
		return
	}
	ref := h.getID(r, "grant_id")
	if ref == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	grant, err := grantStore.GetSecretGrant(r.Context(), ownerID, projectID, ref)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}
	h.respondWithJSON(w, http.StatusOK, grant)
}

func (h *ProjectHandler) updateSecretGrantWithScope(w http.ResponseWriter, r *http.Request, projectRoute bool) {
	callerOwnerID, ok := h.secretGrantCaller(w, r)
	if !ok {
		return
	}
	grantStore, ok := h.store.(projectSecretGrantStore)
	if !ok {
		h.respondWithError(w, http.StatusNotImplemented, errors.New("secret grant store not available"))
		return
	}
	ownerID, projectID, ok := h.secretGrantScope(w, r, callerOwnerID, projectRoute)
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
	grant, err := grantStore.GetSecretGrant(r.Context(), ownerID, projectID, ref)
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

func (h *ProjectHandler) deleteSecretGrantWithScope(w http.ResponseWriter, r *http.Request, projectRoute bool) {
	callerOwnerID, ok := h.secretGrantCaller(w, r)
	if !ok {
		return
	}
	grantStore, ok := h.store.(projectSecretGrantStore)
	if !ok {
		h.respondWithError(w, http.StatusNotImplemented, errors.New("secret grant store not available"))
		return
	}
	ownerID, projectID, ok := h.secretGrantScope(w, r, callerOwnerID, projectRoute)
	if !ok {
		return
	}
	ref := h.getID(r, "grant_id")
	if ref == "" {
		h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
		return
	}
	if err := grantStore.DeleteSecretGrant(r.Context(), ownerID, projectID, ref); err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *ProjectHandler) secretGrantScope(w http.ResponseWriter, r *http.Request, fallbackUserID string, projectRoute bool) (string, *string, bool) {
	if !projectRoute {
		return h.secretGrantScopeFromQuery(w, r, fallbackUserID)
	}
	project, ownerID, ok := h.secretGrantProject(w, r, fallbackUserID)
	if !ok {
		return "", nil, false
	}
	return ownerID, &project.ProjectID, true
}

func (h *ProjectHandler) secretGrantScopeFromQuery(w http.ResponseWriter, r *http.Request, fallbackUserID string) (string, *string, bool) {
	req := SecretGrantRequest{
		ProjectID: r.URL.Query().Get("project_id"),
		Project:   r.URL.Query().Get("project"),
	}
	return h.secretGrantScopeFromRequest(w, r, fallbackUserID, req)
}

func (h *ProjectHandler) secretGrantScopeFromRequest(w http.ResponseWriter, r *http.Request, fallbackUserID string, req SecretGrantRequest) (string, *string, bool) {
	projectRef := strings.TrimSpace(req.ProjectID)
	if projectRef == "" {
		projectRef = strings.TrimSpace(req.Project)
	}
	if projectRef == "" {
		if fallbackUserID == "" {
			// A token of no organization (the global admin token) writes
			// organization-wide grants of the default organization, as the
			// secrets API does.
			fallbackUserID = h.defaultOrganizationID(r)
		}
		if fallbackUserID == "" {
			h.respondWithJSON(w, http.StatusBadRequest, ErrorResponse{Error: "organization_required",
				Message: "an organization-wide grant needs an organization: this token has none and no default organization is set; give a project"})
			return "", nil, false
		}
		if !h.authorizeSecretGrantScope(w, r, fallbackUserID, nil) {
			return "", nil, false
		}
		return fallbackUserID, nil, true
	}
	project, err := h.resolveSecretGrantProject(r, projectRef)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, err)
		return "", nil, false
	}
	if !h.authorizeSecretGrantScope(w, r, project.OwnershipOrgID(), &project.ProjectID) {
		return "", nil, false
	}
	return secretGrantProjectOwner(project, fallbackUserID), &project.ProjectID, true
}

// defaultOrganizationID returns the default organization of the instance, or
// "" when the store has none.
func (h *ProjectHandler) defaultOrganizationID(r *http.Request) string {
	orgs, ok := h.store.(interface {
		GetDefaultOrganization(context.Context) (*models.Organization, error)
	})
	if !ok {
		return ""
	}
	org, err := orgs.GetDefaultOrganization(r.Context())
	if err != nil || org == nil {
		return ""
	}
	return org.OrgID
}

func (h *ProjectHandler) resolveSecretGrantProject(r *http.Request, ref string) (*models.Project, error) {
	if project, err := h.store.GetProjectByID(r.Context(), ref); err == nil {
		return project, nil
	}
	projects, err := h.store.ListProjects(r.Context(), 10000, 0)
	if err != nil {
		return nil, err
	}
	for _, project := range projects {
		if project.ProjectID == ref || project.Name == ref || project.RepoURL == ref {
			return &project, nil
		}
	}
	return nil, store.ErrNotFound
}

func applySecretGrantRequest(grant *models.SecretGrant, req SecretGrantRequest) error {
	if req.Name != "" {
		grant.Name = req.Name
	}
	if grant.Name == "" {
		return fmt.Errorf("secret grant name is required")
	}

	secretPattern := strings.TrimSpace(req.SecretPathPattern)
	secretMatch := strings.TrimSpace(req.SecretPathMatch)
	if secretPattern == "" && req.SecretPathPrefix != "" {
		secretPattern = strings.TrimSpace(req.SecretPathPrefix)
		if secretMatch == "" {
			secretMatch = models.SecretGrantMatchPrefix
		}
	}
	if secretPattern != "" {
		grant.SecretPathPattern = secretPattern
	}
	if secretMatch != "" {
		grant.SecretPathMatch = secretMatch
	}
	if grant.SecretPathMatch == "" {
		grant.SecretPathMatch = models.SecretGrantMatchPrefix
	}
	if grant.SecretPathPattern == "" {
		return fmt.Errorf("secret path pattern is required")
	}
	if !validSecretGrantMatch(grant.SecretPathMatch, false) {
		return fmt.Errorf("invalid secret_path_match %q", grant.SecretPathMatch)
	}
	if err := validateSecretGrantPattern(grant.SecretPathMatch, grant.SecretPathPattern); err != nil {
		return err
	}

	jobPattern := strings.TrimSpace(req.JobNamePattern)
	jobMatch := strings.TrimSpace(req.JobNameMatch)
	if jobPattern == "" && req.JobName != "" {
		jobPattern = strings.TrimSpace(req.JobName)
		if jobMatch == "" {
			jobMatch = models.SecretGrantMatchExact
		}
	}
	if jobPattern != "" {
		grant.JobNamePattern = jobPattern
	}
	if jobMatch != "" {
		grant.JobNameMatch = jobMatch
	}
	if grant.JobNameMatch == "" {
		grant.JobNameMatch = models.SecretGrantMatchAny
	}
	if grant.JobNameMatch == models.SecretGrantMatchAny {
		grant.JobNamePattern = ""
	} else if grant.JobNamePattern == "" {
		return fmt.Errorf("job name pattern is required when job_name_match is %q", grant.JobNameMatch)
	}
	if !validSecretGrantMatch(grant.JobNameMatch, true) {
		return fmt.Errorf("invalid job_name_match %q", grant.JobNameMatch)
	}
	if err := validateSecretGrantPattern(grant.JobNameMatch, grant.JobNamePattern); err != nil {
		return err
	}
	if req.Description != "" {
		grant.Description = req.Description
	}
	if req.ExecutionProfiles != nil {
		for _, profile := range req.ExecutionProfiles {
			if strings.TrimSpace(profile) == "" {
				return fmt.Errorf("execution profile cannot be empty")
			}
		}
		grant.ExecutionProfiles = append([]string(nil), req.ExecutionProfiles...)
	}
	if req.CIOrigins != nil {
		for _, origin := range req.CIOrigins {
			if origin != "base" && origin != "head" {
				return fmt.Errorf("invalid ci_origin %q", origin)
			}
		}
		grant.CIOrigins = append([]string(nil), req.CIOrigins...)
	}
	if err := applySecretGrantRefClasses(grant, req); err != nil {
		return err
	}
	return applySecretGrantDelivery(grant, req)
}

// applySecretGrantRefClasses sets the ref class conditions of a grant from a
// request (docs/ref-classes.md).
func applySecretGrantRefClasses(grant *models.SecretGrant, req SecretGrantRequest) error {
	if req.RefClassesAny != nil {
		if err := refclass.ValidateClasses(req.RefClassesAny); err != nil {
			return fmt.Errorf("ref_classes_any: %w", err)
		}
		grant.RefClassesAny = refclass.Normalize(req.RefClassesAny)
	}
	if req.RefClassesNone != nil {
		if err := refclass.ValidateClasses(req.RefClassesNone); err != nil {
			return fmt.Errorf("ref_classes_none: %w", err)
		}
		grant.RefClassesNone = refclass.Normalize(req.RefClassesNone)
	}
	return nil
}

// applySecretGrantDelivery sets and checks the delivery mode of a grant
// (docs/egress-proxy.md). "env" is the default. "proxy" needs at least one
// proxy host; the job then gets a placeholder, and the egress proxy puts
// the value in the header for those hosts only.
func applySecretGrantDelivery(grant *models.SecretGrant, req SecretGrantRequest) error {
	if d := strings.TrimSpace(req.Delivery); d != "" {
		grant.Delivery = d
	}
	if grant.Delivery == "" {
		grant.Delivery = models.SecretDeliveryEnv
	}
	if grant.Delivery != models.SecretDeliveryEnv && grant.Delivery != models.SecretDeliveryProxy {
		return fmt.Errorf("invalid delivery %q: use %q or %q", grant.Delivery, models.SecretDeliveryEnv, models.SecretDeliveryProxy)
	}
	if req.ProxyHosts != nil {
		hosts := make([]string, 0, len(req.ProxyHosts))
		for _, h := range req.ProxyHosts {
			h = strings.ToLower(strings.TrimSpace(h))
			if err := egress.ValidateHostPattern(h); err != nil {
				return err
			}
			hosts = append(hosts, h)
		}
		grant.ProxyHosts = hosts
	}
	if req.ProxyHeader != nil {
		grant.ProxyHeader = strings.TrimSpace(*req.ProxyHeader)
	}
	if req.ProxyHeaderFormat != nil {
		grant.ProxyHeaderFormat = *req.ProxyHeaderFormat
	}
	if err := egress.ValidateHeader(grant.ProxyHeader); err != nil {
		return err
	}
	if err := egress.ValidateHeaderFormat(grant.ProxyHeaderFormat); err != nil {
		return err
	}
	if grant.ProxyHosts == nil {
		grant.ProxyHosts = []string{}
	}
	if grant.Delivery == models.SecretDeliveryProxy && len(grant.ProxyHosts) == 0 {
		return fmt.Errorf("delivery %q needs at least one proxy_hosts entry", models.SecretDeliveryProxy)
	}
	return nil
}

func validSecretGrantMatch(match string, allowAny bool) bool {
	switch match {
	case models.SecretGrantMatchExact, models.SecretGrantMatchPrefix, models.SecretGrantMatchGlob, models.SecretGrantMatchRegex:
		return true
	case models.SecretGrantMatchAny:
		return allowAny
	default:
		return false
	}
}

func validateSecretGrantPattern(match, pattern string) error {
	switch match {
	case models.SecretGrantMatchGlob:
		if _, err := pathmatch.Match(pattern, ""); err != nil {
			return fmt.Errorf("invalid glob pattern %q: %w", pattern, err)
		}
	case models.SecretGrantMatchRegex:
		if _, err := regexp.Compile(pattern); err != nil {
			return fmt.Errorf("invalid regex pattern %q: %w", pattern, err)
		}
	}
	return nil
}

func secretGrantEquivalent(a, b models.SecretGrant) bool {
	return a.Name == b.Name &&
		a.UserID == b.UserID &&
		stringPtrEqual(a.ProjectID, b.ProjectID) &&
		a.SecretPathMatch == b.SecretPathMatch &&
		a.SecretPathPattern == b.SecretPathPattern &&
		a.JobNameMatch == b.JobNameMatch &&
		a.JobNamePattern == b.JobNamePattern &&
		a.Description == b.Description &&
		slices.Equal(a.ExecutionProfiles, b.ExecutionProfiles) &&
		slices.Equal(a.CIOrigins, b.CIOrigins) &&
		slices.Equal(refclass.Normalize(a.RefClassesAny), refclass.Normalize(b.RefClassesAny)) &&
		slices.Equal(refclass.Normalize(a.RefClassesNone), refclass.Normalize(b.RefClassesNone)) &&
		a.EffectiveDelivery() == b.EffectiveDelivery() &&
		slices.Equal(a.ProxyHosts, b.ProxyHosts) &&
		a.ProxyHeader == b.ProxyHeader &&
		a.ProxyHeaderFormat == b.ProxyHeaderFormat
}

func stringPtrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func secretGrantScopeKey(ownerID string, projectID *string) string {
	if projectID == nil {
		return ownerID + "|"
	}
	return ownerID + "|" + *projectID
}

func parseSecretGrantScopeKey(key string) (string, *string) {
	ownerID, projectID, found := strings.Cut(key, "|")
	if !found || projectID == "" {
		return ownerID, nil
	}
	return ownerID, &projectID
}

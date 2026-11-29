package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/audit"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/authz"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/checkauth"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/config"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/tokencaps"
)

// VCSStarBindingRequest is the body of PUT /api/v1/projects/{id}/vcsstar.
type VCSStarBindingRequest struct {
	// Repository is org/name on the configured VCSStar instance.
	Repository string `json:"repository"`
	// Active defaults to true.
	Active *bool `json:"active,omitempty"`
	// Checkout is "vcsstar" (the default) or "project".
	Checkout string `json:"checkout,omitempty"`
	// ReevaluateOnBaseMove defaults to true.
	ReevaluateOnBaseMove *bool `json:"reevaluate_on_base_move,omitempty"`
}

// VCSStarBindingResponse is a binding and the webhook URL of the project.
type VCSStarBindingResponse struct {
	models.VCSStarBinding
	Repository string `json:"repository"`
	WebhookURL string `json:"webhook_url"`
}

func vcsstarBindingResponse(binding *models.VCSStarBinding) VCSStarBindingResponse {
	return VCSStarBindingResponse{VCSStarBinding: *binding, Repository: binding.FullName(),
		WebhookURL: strings.TrimRight(config.VCSBaseURL, "/") + "/api/v1/webhooks/vcsstar/" + binding.ProjectID}
}

// canManageProject reports whether the caller may change the project's
// integration settings: a token with projects:manage in the project's
// organization (a service or instance token), or a user who owns the
// project.
func canManageProject(ctx context.Context, st any, project *models.Project, capability string) (bool, error) {
	principal := checkauth.GetPrincipalFromContext(ctx)
	user := checkauth.GetUserFromContext(ctx)
	if principal != nil {
		if !principal.HasCapability(capability) || !principal.HasOrganization(project.OrgID) {
			return false, nil
		}
		if principal.CredentialType != "user_token" {
			return true, nil
		}
	}
	if user == nil || !user.IsActive() {
		return false, nil
	}
	roleStore, ok := st.(authz.RoleStore)
	if !ok {
		return false, nil
	}
	identity := authz.IdentityFromPrincipal(principal, user)
	resolver := authz.NewResolver(roleStore)
	if capability == tokencaps.ProjectsRead {
		role, err := resolver.EffectiveRoleForProject(ctx, identity, project.ProjectID)
		return role != "", err
	}
	return resolver.IsProjectOwner(ctx, identity, project.ProjectID)
}

// ServeVCSStarBinding handles /api/v1/projects/{id}/vcsstar: GET, PUT and
// DELETE of the project's VCSStar binding.
func (h *ProjectHandler) ServeVCSStarBinding(w http.ResponseWriter, r *http.Request, projectID string) {
	ctx := r.Context()
	if checkauth.GetUserFromContext(ctx) == nil && checkauth.GetPrincipalFromContext(ctx) == nil {
		h.respondWithError(w, http.StatusUnauthorized, store.ErrUnauthorized)
		return
	}
	bindings, ok := h.store.(store.VCSStarBindingStore)
	if !ok {
		h.respondWithError(w, http.StatusNotImplemented, errors.New("VCSStar bindings are not available"))
		return
	}
	project, err := h.store.GetProjectByID(ctx, projectID)
	if err != nil {
		h.respondWithError(w, http.StatusNotFound, store.ErrNotFound)
		return
	}
	capability := tokencaps.ProjectsManage
	if r.Method == http.MethodGet {
		capability = tokencaps.ProjectsRead
	}
	allowed, err := canManageProject(ctx, h.store, project, capability)
	if err != nil {
		h.respondWithError(w, http.StatusInternalServerError, err)
		return
	}
	if !allowed {
		h.respondWithError(w, http.StatusForbidden, store.ErrForbidden)
		return
	}

	switch r.Method {
	case http.MethodGet:
		binding, err := bindings.GetVCSStarBinding(ctx, project.ProjectID)
		if err != nil {
			h.respondWithError(w, http.StatusNotFound, err)
			return
		}
		h.respondWithJSON(w, http.StatusOK, vcsstarBindingResponse(binding))
	case http.MethodPut:
		var req VCSStarBindingRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			h.respondWithError(w, http.StatusBadRequest, store.ErrInvalidInput)
			return
		}
		instance := vcsstarInstance()
		if instance == "" {
			h.respondWithJSON(w, http.StatusPreconditionFailed, ErrorResponse{Error: "vcsstar_not_configured",
				Message: "set REACTORCIDE_VCS_VCSSTAR_URL on the coordinator first"})
			return
		}
		org, repo, ok := strings.Cut(strings.Trim(strings.TrimSpace(req.Repository), "/"), "/")
		if !ok || org == "" || repo == "" || strings.Contains(repo, "/") {
			h.respondWithJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid_input", Message: "repository must be org/name"})
			return
		}
		checkout := strings.TrimSpace(req.Checkout)
		if checkout == "" {
			checkout = models.VCSStarCheckoutVCSStar
		}
		if checkout != models.VCSStarCheckoutVCSStar && checkout != models.VCSStarCheckoutProject {
			h.respondWithJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid_input", Message: `checkout must be "vcsstar" or "project"`})
			return
		}
		binding := &models.VCSStarBinding{ProjectID: project.ProjectID, Instance: instance, Org: org, Repo: repo,
			Active: req.Active == nil || *req.Active, Checkout: checkout,
			ReevaluateOnBaseMove: req.ReevaluateOnBaseMove == nil || *req.ReevaluateOnBaseMove}
		if err := bindings.PutVCSStarBinding(ctx, binding); err != nil {
			if errors.Is(err, store.ErrConflict) {
				h.respondWithJSON(w, http.StatusConflict, ErrorResponse{Error: "conflict", Message: "the repository is bound to another project"})
				return
			}
			h.respondWithError(w, http.StatusInternalServerError, err)
			return
		}
		saved, err := bindings.GetVCSStarBinding(ctx, project.ProjectID)
		if err != nil {
			h.respondWithError(w, http.StatusInternalServerError, err)
			return
		}
		audit.Record(ctx, h.store, project.OwnershipOrgID(), "vcsstar_binding.put", "project", project.ProjectID,
			models.JSONB{"repository": saved.FullName(), "instance": saved.Instance, "active": saved.Active,
				"checkout": saved.Checkout, "reevaluate_on_base_move": saved.ReevaluateOnBaseMove})
		h.respondWithJSON(w, http.StatusOK, vcsstarBindingResponse(saved))
	case http.MethodDelete:
		if err := bindings.DeleteVCSStarBinding(ctx, project.ProjectID); err != nil {
			h.respondWithError(w, http.StatusNotFound, err)
			return
		}
		audit.Record(ctx, h.store, project.OwnershipOrgID(), "vcsstar_binding.delete", "project", project.ProjectID, models.JSONB{})
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

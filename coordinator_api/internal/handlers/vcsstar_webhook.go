package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/sirupsen/logrus"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/config"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/vcs"
)

// VCSStar webhooks (docs/vcsstar.md). Each project has its own URL,
// /api/v1/webhooks/vcsstar/<project_id>. The project names the binding, the
// binding names the one repository that the URL accepts, and the webhook
// secret of the project verifies the signature.

// maxVCSStarWebhookBody bounds a delivery.
const maxVCSStarWebhookBody = 10 << 20

// maxBaseMoveReevaluations bounds the pull requests that one base push
// evaluates again.
const maxBaseMoveReevaluations = 50

// vcsstarEventResolver reads the pull request, comment or review of a signed
// VCSStar event. *vcs.VCSStarClient implements it.
type vcsstarEventResolver interface {
	ResolveEvent(ctx context.Context, ev *vcs.VCSStarEvent, opts vcs.VCSStarResolveOptions) (*vcs.WebhookEvent, error)
	ListOpenPullRequests(ctx context.Context, repo, baseRef string) ([]*vcs.PullRequestInfo, error)
}

// vcsstarInstance returns the host of the configured instance, lowercase.
func vcsstarInstance() string {
	parsed, err := url.Parse(strings.TrimSpace(config.VCSStarURL))
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Host)
}

// vcsstarBinding returns the binding of a project, or nil.
func (h *WebhookHandler) vcsstarBinding(ctx context.Context, project *models.Project) *models.VCSStarBinding {
	if project == nil {
		return nil
	}
	bindings, ok := h.store.(store.VCSStarBindingStore)
	if !ok {
		return nil
	}
	binding, err := bindings.GetVCSStarBinding(ctx, project.ProjectID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			h.logger.WithError(err).WithField("project", project.Name).Warn("Could not read the VCSStar binding")
		}
		return nil
	}
	return binding
}

// vcsstarEventSource reports whether VCSStar is the event source of the
// project: an active binding and a configured VCSStar client.
func (h *WebhookHandler) vcsstarEventSource(ctx context.Context, project *models.Project) (*models.VCSStarBinding, bool) {
	if _, ok := h.vcsClients[vcs.VCSStar]; !ok {
		return nil, false
	}
	binding := h.vcsstarBinding(ctx, project)
	if binding == nil || !binding.Active {
		return nil, false
	}
	return binding, true
}

// vcsstarCheckoutURL is the clone URL of the base repository for a binding.
// It is "" when jobs clone from VCSStar.
func vcsstarCheckoutURL(binding *models.VCSStarBinding, project *models.Project) string {
	if binding == nil || project == nil || binding.Checkout != models.VCSStarCheckoutProject {
		return ""
	}
	canonical := strings.TrimSuffix(strings.TrimSpace(project.RepoURL), "/")
	if canonical == "" {
		return ""
	}
	return "https://" + canonical + ".git"
}

func respondIgnored(w http.ResponseWriter, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ignored", "reason": reason})
}

func respondStatus(w http.ResponseWriter, status string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": status})
}

// HandleVCSStarWebhook receives a VCSStar delivery for one project.
//
// Order: the project and its binding, the signature with the project secret,
// the event kind against the signed body, the repository against the
// binding. Only then does the coordinator call VCSStar or record anything. A
// delivery that starts nothing answers 200 {"status":"ignored"} so VCSStar
// does not retry it.
func (h *WebhookHandler) HandleVCSStarWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/webhooks/vcsstar"), "/")
	if projectID == "" || strings.Contains(projectID, "/") {
		http.Error(w, "the webhook URL must name a project: /api/v1/webhooks/vcsstar/<project_id>", http.StatusNotFound)
		return
	}
	globalClient, ok := h.vcsClients[vcs.VCSStar]
	if !ok {
		http.Error(w, "VCSStar is not configured (REACTORCIDE_VCS_VCSSTAR_URL)", http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxVCSStarWebhookBody+1))
	if err != nil || len(body) > maxVCSStarWebhookBody {
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}
	project, err := h.store.GetProjectByID(ctx, projectID)
	if err != nil {
		http.Error(w, "project not found", http.StatusNotFound)
		return
	}
	binding := h.vcsstarBinding(ctx, project)
	if binding == nil {
		http.Error(w, "the project has no VCSStar binding", http.StatusNotFound)
		return
	}

	candidates := h.resolveWebhookSecretCandidates(ctx, project, vcs.VCSStar)
	if len(candidates) == 0 {
		h.logger.WithField("project", project.Name).Error("VCSStar webhook secret not configured; rejecting request")
		http.Error(w, "Webhook secret not configured", http.StatusInternalServerError)
		return
	}
	signature := r.Header.Get(vcs.VCSStarSignatureHeader)
	matched := false
	for _, candidate := range candidates {
		if vcs.ValidateVCSStarSignature(body, signature, candidate.Secret) != nil {
			continue
		}
		matched = true
		if candidate.RotationID != "" {
			h.touchWebhookSecretLastUsed(ctx, candidate.RotationID)
		}
		break
	}
	if !matched {
		h.logger.WithField("project", project.Name).Warn("Invalid VCSStar webhook signature")
		http.Error(w, "Invalid webhook signature", http.StatusUnauthorized)
		return
	}

	ev, err := vcs.ParseVCSStarEvent(body)
	if err != nil {
		http.Error(w, "Failed to parse webhook", http.StatusBadRequest)
		return
	}
	if header := strings.TrimSpace(r.Header.Get(vcs.VCSStarEventHeader)); header != ev.Kind {
		// The header is not signed; the body is. A difference is a broken or
		// altered delivery.
		http.Error(w, "X-Vcsstar-Event does not match the signed event kind", http.StatusBadRequest)
		return
	}
	deliveryID := strings.TrimSpace(r.Header.Get(vcs.VCSStarDeliveryHeader))
	fields := logrus.Fields{"provider": vcs.VCSStar, "project": project.Name, "kind": ev.Kind,
		"lane": ev.Lane, "seq": ev.Seq, "delivery_id": deliveryID}
	if ev.Repo == nil {
		h.logger.WithFields(fields).Debug("VCSStar event without a repository; ignored")
		respondIgnored(w, "the event has no repository")
		return
	}
	if !binding.Matches(ev.Repo.Instance, ev.Repo.Org, ev.Repo.Name) || !strings.EqualFold(ev.Lane, ev.FullName()) {
		h.logger.WithFields(fields).WithField("repository", ev.FullName()).Warn("VCSStar delivery for another repository; ignored")
		respondIgnored(w, "the repository is not the bound repository of this project")
		return
	}
	if instance := vcsstarInstance(); instance != "" && instance != binding.Instance {
		h.logger.WithFields(fields).WithField("instance", binding.Instance).Warn("VCSStar binding names another instance; ignored")
		respondIgnored(w, "the binding names another VCSStar instance")
		return
	}
	if !binding.Active {
		h.logger.WithFields(fields).Info("VCSStar binding is not active; delivery verified and ignored")
		respondIgnored(w, "the VCSStar binding of the project is not active")
		return
	}
	if !vcs.VCSStarKindTriggers(ev.Kind) && ev.Kind != "pr_comment" && ev.Kind != "pr_review" {
		respondIgnored(w, "the event kind starts nothing")
		return
	}

	client := h.getStatusClient(ctx, project, vcs.VCSStar, globalClient)
	resolver, ok := client.(vcsstarEventResolver)
	if !ok {
		http.Error(w, "VCSStar client unavailable", http.StatusInternalServerError)
		return
	}
	event, err := resolver.ResolveEvent(ctx, ev, vcs.VCSStarResolveOptions{CheckoutURL: vcsstarCheckoutURL(binding, project)})
	if err != nil {
		if errors.Is(err, vcs.ErrVCSStarHeadMoved) {
			h.logger.WithFields(fields).WithError(err).Info("VCSStar event superseded")
			respondIgnored(w, "superseded: the pull request moved after the event")
			return
		}
		h.logger.WithFields(fields).WithError(err).Warn("Could not read the VCSStar event data")
		// VCSStar retries a failed delivery.
		http.Error(w, "Could not read the event data from VCSStar", http.StatusBadGateway)
		return
	}
	if event == nil {
		respondIgnored(w, "the event starts nothing")
		return
	}
	event.DeliveryID = deliveryID
	event.ReplayKey = ev.ReplayKey(binding.Instance)
	h.logger.WithFields(fields).WithField("generic_event", event.GenericEvent).Info("Received VCSStar event")

	switch {
	case event.PullRequestReview != nil:
		if err := h.processReview(ctx, event, project); err != nil {
			h.logger.WithError(err).Warn("Could not process VCSStar review")
			http.Error(w, "Could not process pull request review", http.StatusInternalServerError)
			return
		}
		respondStatus(w, "ok")
		return
	case event.IssueComment != nil:
		if err := h.processApprovalComment(ctx, event, project); err != nil {
			h.logger.WithError(err).Warn("Could not process VCSStar comment")
			http.Error(w, "Could not process CI approval comment", http.StatusBadRequest)
			return
		}
		respondStatus(w, "ok")
		return
	}
	if event.GenericEvent == vcs.EventUnknown {
		respondIgnored(w, "the event kind starts nothing")
		return
	}
	if h.refuseRateLimitedWebhook(w, project, event) {
		return
	}
	switch {
	case event.PullRequest != nil:
		if err := h.processPullRequestEvent(event, client, project); err != nil {
			h.logger.WithError(err).Error("Failed to process VCSStar pull request event")
			http.Error(w, "Failed to process event", http.StatusInternalServerError)
			return
		}
	case event.Push != nil:
		if err := h.processPushEvent(event, client, project); err != nil {
			h.logger.WithError(err).Error("Failed to process VCSStar push event")
			http.Error(w, "Failed to process event", http.StatusInternalServerError)
			return
		}
		if event.GenericEvent == vcs.EventPush && binding.ReevaluateOnBaseMove && !event.Push.Deleted {
			h.reevaluateForBaseMove(ctx, project, client, resolver, event)
		}
	}
	respondStatus(w, "ok")
}

// reevaluateForBaseMove starts a new evaluation of each open pull request
// into the pushed branch. VCSStar moves the base revision of those pull
// requests without a pull request event, so a result for the old base must
// not stay the newest result. The admission actor of each evaluation is the
// earlier actor of its head, not the pusher of the base; the pusher is the
// starter.
func (h *WebhookHandler) reevaluateForBaseMove(ctx context.Context, project *models.Project, client vcs.Client,
	resolver vcsstarEventResolver, push *vcs.WebhookEvent) {
	branch := strings.TrimPrefix(push.Push.Ref, "refs/heads/")
	fields := logrus.Fields{"project": project.Name, "branch": branch, "base_sha": push.Push.After}
	prs, err := resolver.ListOpenPullRequests(ctx, push.Repository.FullName, branch)
	if err != nil {
		h.logger.WithError(err).WithFields(fields).Warn("Could not list the pull requests of a moved base")
		return
	}
	if len(prs) > maxBaseMoveReevaluations {
		h.logger.WithFields(fields).WithField("count", len(prs)).Warn("Too many open pull requests; evaluating the first ones again")
		prs = prs[:maxBaseMoveReevaluations]
	}
	starter := h.webhookActor(ctx, push)
	for _, pr := range prs {
		// A later push can move the base before this delivery arrives.
		if pr.HeadSHA == "" || pr.BaseSHA != push.Push.After {
			continue
		}
		target := &prTarget{Provider: vcs.VCSStar, Repo: push.Repository.FullName, CloneURL: push.Repository.CloneURL,
			Client: client, PR: pr}
		id := fmt.Sprintf("%d:%s", pr.Number, push.Push.After)
		h.startCoordinatorEvent(ctx, project, target, models.CIEventSourceBaseMoved, id, starter)
	}
}

package handlers

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/config"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/corndogs"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/vcs"
)

// vcsstarWebhookStore is the event store with one project and its binding.
type vcsstarWebhookStore struct {
	*eventWebhookStore
	project *models.Project
	binding *models.VCSStarBinding
}

func (s *vcsstarWebhookStore) GetProjectByID(_ context.Context, id string) (*models.Project, error) {
	if s.project != nil && s.project.ProjectID == id {
		return s.project, nil
	}
	return nil, store.ErrNotFound
}

func (s *vcsstarWebhookStore) GetVCSStarBinding(_ context.Context, projectID string) (*models.VCSStarBinding, error) {
	if s.binding != nil && s.binding.ProjectID == projectID {
		return s.binding, nil
	}
	return nil, store.ErrNotFound
}
func (s *vcsstarWebhookStore) PutVCSStarBinding(context.Context, *models.VCSStarBinding) error {
	return nil
}
func (s *vcsstarWebhookStore) DeleteVCSStarBinding(context.Context, string) error { return nil }

// fakeVCSStarClient resolves events from fixed data.
type fakeVCSStarClient struct {
	*MockVCSClient
	resolved  []*vcs.VCSStarEvent
	resolve   func(ev *vcs.VCSStarEvent) (*vcs.WebhookEvent, error)
	openPRs   []*vcs.PullRequestInfo
	checkouts []string
}

func (c *fakeVCSStarClient) GetProvider() vcs.Provider { return vcs.VCSStar }

func (c *fakeVCSStarClient) ResolveEvent(_ context.Context, ev *vcs.VCSStarEvent, opts vcs.VCSStarResolveOptions) (*vcs.WebhookEvent, error) {
	c.resolved = append(c.resolved, ev)
	c.checkouts = append(c.checkouts, opts.CheckoutURL)
	return c.resolve(ev)
}

func (c *fakeVCSStarClient) ListOpenPullRequests(context.Context, string, string) ([]*vcs.PullRequestInfo, error) {
	return c.openPRs, nil
}

const vcsstarTestHead = "a000000000000000000000000000000000000001"
const vcsstarTestBase = "b000000000000000000000000000000000000001"

func vcsstarPREvent(ev *vcs.VCSStarEvent) (*vcs.WebhookEvent, error) {
	return &vcs.WebhookEvent{Provider: vcs.VCSStar, EventType: ev.Kind, GenericEvent: vcs.GenericEventFromVCSStar(ev.Kind, ""),
		SenderLogin: "github/todpunk",
		Repository:  vcs.RepositoryInfo{FullName: "acme/app", CloneURL: "https://vcsstar.test/acme/app.git"},
		PullRequest: &vcs.PullRequestInfo{Number: int(ev.Payload.Number), Action: "opened", HeadSHA: vcsstarTestHead,
			HeadRef: "feature", BaseRef: "main", BaseSHA: vcsstarTestBase, AuthorLogin: "github/todpunk"}}, nil
}

type vcsstarTestEnv struct {
	handler *WebhookHandler
	store   *vcsstarWebhookStore
	client  *fakeVCSStarClient
	project *models.Project
}

func newVCSStarTestEnv(t *testing.T) *vcsstarTestEnv {
	t.Helper()
	previous := config.VCSStarURL
	config.VCSStarURL = "https://vcsstar.test"
	t.Cleanup(func() { config.VCSStarURL = previous })

	project := webhookTestProject()
	st := &vcsstarWebhookStore{eventWebhookStore: &eventWebhookStore{WebhookMockStore: &WebhookMockStore{}}, project: project,
		binding: &models.VCSStarBinding{ProjectID: project.ProjectID, Instance: "vcsstar.test", Org: "acme", Repo: "app",
			Active: true, Checkout: models.VCSStarCheckoutVCSStar, ReevaluateOnBaseMove: true}}
	st.GetProjectByRepoURLFunc = func(context.Context, string) (*models.Project, error) { return project, nil }
	handler := NewWebhookHandler(st, corndogs.NewMockClient())
	handler.SetTokenResolver(testTokenResolver())
	client := &fakeVCSStarClient{MockVCSClient: &MockVCSClient{}, resolve: vcsstarPREvent}
	handler.AddVCSClient(vcs.VCSStar, client)
	return &vcsstarTestEnv{handler: handler, store: st, client: client, project: project}
}

func vcsstarBody(t *testing.T, ev map[string]any) []byte {
	t.Helper()
	body, err := json.Marshal(ev)
	require.NoError(t, err)
	return body
}

func vcsstarPRBody(t *testing.T, seq int) []byte {
	return vcsstarBody(t, map[string]any{"lane": "acme/app", "seq": seq, "kind": "pr_opened", "at": 1,
		"actor":   map[string]any{"user_id": "8f0c", "domain": "github.com", "handle": "todpunk"},
		"repo":    map[string]any{"org": "acme", "name": "app"},
		"payload": map[string]any{"type": "pull_request", "number": 7, "head_sha": vcsstarTestHead, "base_sha": vcsstarTestBase}})
}

func (e *vcsstarTestEnv) deliver(t *testing.T, kind, delivery, secret string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/vcsstar/"+e.project.ProjectID, bytes.NewReader(body))
	req.Header.Set(vcs.VCSStarEventHeader, kind)
	req.Header.Set(vcs.VCSStarDeliveryHeader, delivery)
	req.Header.Set(vcs.VCSStarSignatureHeader, "sha256="+hex.EncodeToString(mac.Sum(nil)))
	w := httptest.NewRecorder()
	e.handler.HandleVCSStarWebhook(w, req)
	return w
}

// A delivery, its retry, and a delivery of the same event to a second
// endpoint (another delivery ID, the same lane and sequence) start one
// evaluation.
func TestVCSStarWebhookReplayStartsOneEvaluation(t *testing.T) {
	env := newVCSStarTestEnv(t)
	body := vcsstarPRBody(t, 3)

	for _, delivery := range []string{"d-1", "d-1", "d-2"} {
		w := env.deliver(t, "pr_opened", delivery, "test-secret", body)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}

	require.Len(t, env.store.CreateJobCalls, 1, "one eval job for one event")
	require.Len(t, env.store.events, 1)
	event := env.store.events[0]
	assert.Equal(t, "vcsstar:vcsstar.test:acme/app:3", *event.IdempotencyKey)
	assert.Equal(t, "d-1", event.DeliveryID)
	assert.Equal(t, "vcsstar", event.Provider)
	assert.Equal(t, vcsstarTestBase, event.BaseSHA)
	assert.Equal(t, vcsstarTestHead, event.CommitSHA)
	job := env.store.CreateJobCalls[0]
	require.NotNil(t, job.SourceURL)
	assert.Equal(t, "https://vcsstar.test/acme/app.git", *job.SourceURL)
}

func TestVCSStarWebhookRefusesABadSignature(t *testing.T) {
	env := newVCSStarTestEnv(t)
	w := env.deliver(t, "pr_opened", "d-1", "wrong-secret", vcsstarPRBody(t, 3))
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Empty(t, env.client.resolved, "nothing is read from VCSStar before the signature is valid")
	assert.Empty(t, env.store.events)
	assert.Empty(t, env.store.CreateJobCalls)
}

func TestVCSStarWebhookIgnoresAnotherRepository(t *testing.T) {
	env := newVCSStarTestEnv(t)
	body := vcsstarBody(t, map[string]any{"lane": "acme/other", "seq": 1, "kind": "pr_opened",
		"repo": map[string]any{"org": "acme", "name": "other"}, "payload": map[string]any{"type": "pull_request", "number": 7}})
	w := env.deliver(t, "pr_opened", "d-1", "test-secret", body)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "ignored")
	assert.Empty(t, env.client.resolved)
	assert.Empty(t, env.store.events)

	// The repository of another instance is another repository.
	body = vcsstarBody(t, map[string]any{"lane": "acme/app", "seq": 1, "kind": "pr_opened",
		"repo": map[string]any{"org": "acme", "name": "app", "instance": "other.test"}, "payload": map[string]any{"number": 7}})
	w = env.deliver(t, "pr_opened", "d-2", "test-secret", body)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, env.client.resolved)
	assert.Empty(t, env.store.CreateJobCalls)
}

func TestVCSStarWebhookRefusesAKindMismatch(t *testing.T) {
	env := newVCSStarTestEnv(t)
	w := env.deliver(t, "status_set", "d-1", "test-secret", vcsstarPRBody(t, 3))
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Empty(t, env.store.events)
}

func TestVCSStarWebhookIgnoresStatusAndInactiveBinding(t *testing.T) {
	env := newVCSStarTestEnv(t)
	body := vcsstarBody(t, map[string]any{"lane": "acme/app", "seq": 4, "kind": "status_set",
		"repo":    map[string]any{"org": "acme", "name": "app"},
		"payload": map[string]any{"type": "status", "sha": vcsstarTestHead, "context": "Reactorcide Checks", "state": "success"}})
	w := env.deliver(t, "status_set", "d-1", "test-secret", body)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "ignored")
	assert.Empty(t, env.client.resolved, "a status notification is not a trigger")

	env.store.binding.Active = false
	w = env.deliver(t, "pr_opened", "d-2", "test-secret", vcsstarPRBody(t, 5))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "not active")
	assert.Empty(t, env.store.CreateJobCalls)
}

func TestVCSStarWebhookSupersededEventStartsNothing(t *testing.T) {
	env := newVCSStarTestEnv(t)
	env.client.resolve = func(*vcs.VCSStarEvent) (*vcs.WebhookEvent, error) {
		return nil, vcs.ErrVCSStarHeadMoved
	}
	w := env.deliver(t, "pr_opened", "d-1", "test-secret", vcsstarPRBody(t, 3))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "superseded")
	assert.Empty(t, env.store.CreateJobCalls)
}

func TestVCSStarWebhookProjectCheckoutUsesTheMirror(t *testing.T) {
	env := newVCSStarTestEnv(t)
	env.store.binding.Checkout = models.VCSStarCheckoutProject
	w := env.deliver(t, "pr_opened", "d-1", "test-secret", vcsstarPRBody(t, 3))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, env.client.checkouts, 1)
	assert.Equal(t, "https://github.com/test-org/test-repo.git", env.client.checkouts[0])
}

// While VCSStar is the event source, a GitHub delivery of the same change is
// a mirror echo and starts nothing.
func TestGitHubDeliveryIgnoredWhileVCSStarIsTheEventSource(t *testing.T) {
	env := newVCSStarTestEnv(t)
	env.handler.AddVCSClient(vcs.GitHub, &MockVCSClient{ParseWebhookFunc: func(*http.Request) (*vcs.WebhookEvent, error) {
		return prWebhookEvent(), nil
	}})
	body := makePRWebhookBody("test-org/test-repo", "https://github.com/test-org/test-repo.git", "abc123", "feature", "main", 42)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "pull_request")
	req.Header.Set("X-GitHub-Delivery", "gh-1")
	req.Header.Set("X-Hub-Signature-256", signBody("test-secret", body))
	w := httptest.NewRecorder()
	env.handler.HandleGitHubWebhook(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, strings.ToLower(w.Body.String()), "come from vcsstar")
	assert.Empty(t, env.store.CreateJobCalls)

	// Without the binding the GitHub delivery runs as before.
	env.store.binding = nil
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "pull_request")
	req.Header.Set("X-GitHub-Delivery", "gh-2")
	req.Header.Set("X-Hub-Signature-256", signBody("test-secret", body))
	w = httptest.NewRecorder()
	env.handler.HandleGitHubWebhook(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Len(t, env.store.CreateJobCalls, 1)
}

// A push to a base branch evaluates each open pull request into it again.
// The pusher of the base does not become the head actor of those pull
// requests.
func TestVCSStarBasePushEvaluatesOpenPullRequests(t *testing.T) {
	env := newVCSStarTestEnv(t)
	env.project.PushRefs = []string{"refs/heads/main"}
	newBase := "b000000000000000000000000000000000000002"
	env.client.resolve = func(ev *vcs.VCSStarEvent) (*vcs.WebhookEvent, error) {
		return &vcs.WebhookEvent{Provider: vcs.VCSStar, EventType: "push", GenericEvent: vcs.EventPush, SenderLogin: "maintainer@example.com",
			Repository: vcs.RepositoryInfo{FullName: "acme/app", CloneURL: "https://vcsstar.test/acme/app.git"},
			Push:       &vcs.PushInfo{Ref: "refs/heads/main", Before: vcsstarTestBase, After: newBase}}, nil
	}
	env.client.openPRs = []*vcs.PullRequestInfo{{Number: 7, HeadSHA: vcsstarTestHead, HeadRef: "feature", BaseRef: "main",
		BaseSHA: newBase, AuthorLogin: "contributor@example.com", State: "open"},
		{Number: 8, HeadSHA: vcsstarTestHead, BaseRef: "main", BaseSHA: "later-base", State: "open"}}
	body := vcsstarBody(t, map[string]any{"lane": "acme/app", "seq": 9, "kind": "push",
		"repo": map[string]any{"org": "acme", "name": "app"}, "payload": map[string]any{"type": "push", "ref": "refs/heads/main",
			"before": vcsstarTestBase, "after": newBase}})
	w := env.deliver(t, "push", "d-1", "test-secret", body)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	require.Len(t, env.store.events, 2, "the push and one pull request")
	push, pr := env.store.events[0], env.store.events[1]
	assert.Equal(t, models.CIEventSourceWebhook, push.Source)
	assert.Equal(t, models.CIEventSourceBaseMoved, pr.Source)
	require.NotNil(t, pr.PRNumber)
	assert.Equal(t, 7, *pr.PRNumber)
	assert.Equal(t, vcsstarTestHead, pr.CommitSHA)
	assert.Equal(t, newBase, pr.BaseSHA, "the evaluation tests the moved base")
	assert.Equal(t, "contributor@example.com", pr.Actor, "the head actor stays the earlier actor")
	assert.Len(t, env.store.CreateJobCalls, 2)

	// The same push again starts nothing new.
	w = env.deliver(t, "push", "d-2", "test-secret", body)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Len(t, env.store.CreateJobCalls, 2)
}

func TestProjectPushScopeBeforeAdmission(t *testing.T) {
	env := newVCSStarTestEnv(t)
	env.project.TargetBranches = nil
	env.project.PushRefs = []string{"refs/heads/main"}
	for _, tc := range []struct {
		ref      string
		kind     vcs.EventType
		admitted bool
	}{
		{"refs/heads/topic", vcs.EventPush, false},
		{"refs/heads/main", vcs.EventPush, true},
		{"refs/tags/v1", vcs.EventTagCreated, true},
	} {
		ev := &vcs.WebhookEvent{GenericEvent: tc.kind, Push: &vcs.PushInfo{Ref: tc.ref}}
		require.Equal(t, tc.admitted, shouldProcessPush(env.project, ev), tc.ref)
	}
	push := &vcs.WebhookEvent{Provider: vcs.VCSStar, GenericEvent: vcs.EventPush,
		Push: &vcs.PushInfo{Ref: "refs/heads/topic", After: vcsstarTestHead}}
	for _, pushFirst := range []bool{true, false} {
		env := newVCSStarTestEnv(t)
		env.project.TargetBranches = nil
		env.project.PushRefs = []string{"refs/heads/main"}
		if pushFirst {
			require.NoError(t, env.handler.processPushEvent(push, env.client, env.project))
		}
		w := env.deliver(t, "pr_opened", "d-1", "test-secret", vcsstarPRBody(t, 3))
		require.Equal(t, http.StatusOK, w.Code)
		if !pushFirst {
			require.NoError(t, env.handler.processPushEvent(push, env.client, env.project))
		}
		require.Len(t, env.store.events, 1)
		require.NotNil(t, env.store.events[0].PRNumber)
		require.Len(t, env.store.CreateJobCalls, 1)
	}
}

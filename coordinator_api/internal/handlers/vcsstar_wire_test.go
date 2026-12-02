package handlers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	rpctransport "github.com/catalystcommunity/csilgen/transports/go"
	api "github.com/catalystcommunity/vcsstar/clients/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/vcs"
)

// wireVCSStar is a VCSStar CSIL-RPC server that answers with the VCSStar wire
// form: pull request branches are full refs ("refs/heads/main").
type wireVCSStar struct {
	mu      sync.Mutex
	pr      api.PullRequest
	reviews []api.SetStatusRequest
}

func (f *wireVCSStar) set(pr api.PullRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pr = pr
}

func (f *wireVCSStar) serve(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req, err := rpctransport.DecodeRpcRequest(body)
		require.NoError(t, err)
		f.mu.Lock()
		defer f.mu.Unlock()
		reply := func(variant string, payload []byte, err error) {
			require.NoError(t, err)
			out, err := rpctransport.NewRpcResponseOk(variant, payload).Encode()
			require.NoError(t, err)
			_, _ = w.Write(out)
		}
		switch req.Service + "/" + req.Op {
		case "Repos/get":
			payload, err := api.EncodeRepo(api.Repo{Org: "acme", Name: "app", VcsType: "git", Visibility: "public",
				DefaultBranch: "main", HttpsUrl: "https://vcsstar.test/acme/app.git"})
			reply("Repo", payload, err)
		case "PullRequests/get":
			payload, err := api.EncodePullRequest(f.pr)
			reply("PullRequest", payload, err)
		case "PullRequests/list":
			var page api.PrPage
			if f.pr.State == "open" {
				listed := f.pr
				// VCSStar refreshes the cached merge base only on get.
				listed.MergeBaseSha = nil
				page.PullRequests = []api.PullRequest{listed}
			}
			payload, err := api.EncodePrPage(page)
			reply("PrPage", payload, err)
		case "Repos/diff":
			in, err := api.DecodeDiffRequest(req.Payload)
			require.NoError(t, err)
			require.Equal(t, f.pr.HeadSha, in.Head)
			path := "README.md"
			if in.Base == "merge-base" {
				path = "crypto/keys.rs"
			}
			payload, err := api.EncodeDiffResponse(api.DiffResponse{Files: []api.FileDiff{{NewPath: &path}}})
			reply("DiffResponse", payload, err)
		case "Statuses/set":
			in, err := api.DecodeSetStatusRequest(req.Payload)
			require.NoError(t, err)
			if in.Context == ReviewsStatusContext {
				f.reviews = append(f.reviews, in)
			}
			payload, err := api.EncodeCommitStatus(api.CommitStatus{Sha: in.Sha, Context: in.Context, State: in.State,
				BaseSha: in.BaseSha, Reporter: api.Identity{UserId: "reactorcide", Domain: "svc.vcsstar.test"}})
			reply("CommitStatus", payload, err)
		default:
			out, err := rpctransport.NewRpcResponseTransportError(rpctransport.StatusUnknownServiceOrOp, "unknown").Encode()
			require.NoError(t, err)
			_, _ = w.Write(out)
		}
	}))
}

func wirePR(head, base string) api.PullRequest {
	return api.PullRequest{Repo: api.RepoRef{Org: "acme", Name: "app"}, Number: 7, Title: "Change",
		Author: api.Identity{UserId: "8f0c", Domain: "github.com", Handle: strPtr("todpunk")}, State: "open",
		BaseRef: "refs/heads/main", Head: api.PrHead{Repo: api.RepoRef{Org: "acme", Name: "app"}, Ref: "refs/heads/feature"},
		BaseSha: base, HeadSha: head, Mergeable: "clean"}
}

// newWireVCSStarTestEnv is the VCSStar webhook test environment with the real
// VCSStar client and a server that sends the VCSStar wire form.
func newWireVCSStarTestEnv(t *testing.T) (*vcsstarTestEnv, *wireVCSStar) {
	t.Helper()
	env := newVCSStarTestEnv(t)
	env.project.AllowedEventTypes = append(env.project.AllowedEventTypes, "pull_request_merged")
	fake := &wireVCSStar{}
	server := fake.serve(t)
	t.Cleanup(server.Close)
	client, err := vcs.NewVCSStarClient(vcs.Config{BaseURL: server.URL, Token: "vcs_test_token", AllowInsecureTransport: true})
	require.NoError(t, err)
	env.handler.AddVCSClient(vcs.VCSStar, client)
	return env, fake
}

func wirePRBody(t *testing.T, kind string, seq int, head string) []byte {
	return vcsstarBody(t, map[string]any{"lane": "acme/app", "seq": seq, "kind": kind, "at": 1,
		"actor":   map[string]any{"user_id": "8f0c", "domain": "github.com", "handle": "todpunk"},
		"repo":    map[string]any{"org": "acme", "name": "app"},
		"payload": map[string]any{"type": "pull_request", "number": 7, "head_sha": head, "base_ref": "refs/heads/main"}})
}

// The VCSStar wire form names pull request branches with full refs. A project
// that names only "main" must select each pull request event, give the
// evaluator the short branch name, check out the expected revision, and start
// one run for a redelivery.
func TestVCSStarWireFormMatchesShortBranchFilters(t *testing.T) {
	env, fake := newWireVCSStarTestEnv(t)
	require.Equal(t, []string{"main"}, []string(env.project.TargetBranches))

	head1 := "a000000000000000000000000000000000000001"
	head2 := "a000000000000000000000000000000000000002"
	merged := "c000000000000000000000000000000000000001"
	mergedPR := wirePR(head2, vcsstarTestBase)
	mergedPR.State, mergedPR.MergedCommit = "merged", strPtr(merged)

	steps := []struct {
		kind, head, checkout string
		pr                   api.PullRequest
		event                vcs.EventType
	}{
		{"pr_opened", head1, head1, wirePR(head1, vcsstarTestBase), vcs.EventPullRequestOpened},
		{"pr_head_moved", head2, head2, wirePR(head2, vcsstarTestBase), vcs.EventPullRequestUpdated},
		{"pr_retargeted", head2, head2, wirePR(head2, "b000000000000000000000000000000000000002"), vcs.EventPullRequestUpdated},
		{"pr_merged", head2, merged, mergedPR, vcs.EventPullRequestMerged},
	}
	for i, step := range steps {
		fake.set(step.pr)
		body := wirePRBody(t, step.kind, 10+i, step.head)
		for _, delivery := range []string{"d-" + step.kind, "d-" + step.kind + "-again"} {
			w := env.deliver(t, step.kind, delivery, "test-secret", body)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.NotContains(t, w.Body.String(), "ignored", "%s must be selected by the main branch filter", step.kind)
		}
		require.Len(t, env.store.events, i+1, "%s: one event for a delivery and its redelivery", step.kind)
		require.Len(t, env.store.CreateJobCalls, i+1, "%s: one evaluation", step.kind)

		event := env.store.events[i]
		assert.Equal(t, "main", event.Branch, step.kind)
		assert.Equal(t, "feature", event.Ref, step.kind)
		assert.Equal(t, "main", event.Summary.BaseRef, step.kind)
		assert.Equal(t, "feature", event.Summary.HeadRef, step.kind)
		assert.Equal(t, string(step.event), event.EventType, step.kind)

		job := env.store.CreateJobCalls[i]
		require.NotNil(t, job.SourceRef)
		assert.Equal(t, step.checkout, *job.SourceRef, "%s: the worker checks out the expected revision", step.kind)
		envVars := map[string]any(job.JobEnvVars)
		assert.Equal(t, "main", envVars["REACTORCIDE_BRANCH"], step.kind)
		assert.Equal(t, "main", envVars["REACTORCIDE_BASE_REF"], step.kind)
		assert.Equal(t, "feature", envVars["REACTORCIDE_HEAD_REF"], step.kind)
		metadata, err := vcs.MetadataFromJob(job)
		require.NoError(t, err)
		require.NotNil(t, metadata)
		assert.Equal(t, step.checkout, metadata.CommitSHA, "%s: the evaluation reports on the commit it builds", step.kind)
	}
}

func (f *wireVCSStar) assertReview(t *testing.T, count int, head, base, state, summary string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Len(t, f.reviews, count)
	got := f.reviews[count-1]
	assert.Equal(t, head, got.Sha)
	require.NotNil(t, got.BaseSha)
	assert.Equal(t, base, *got.BaseSha)
	assert.Equal(t, state, got.State)
	require.NotNil(t, got.Description)
	assert.Contains(t, *got.Description, summary)
}

func requireCryptoReview(env *vcsstarTestEnv) {
	reviews := []models.RequiredReview{{ID: "crypto", Paths: []string{"crypto/**"}, Accept: []string{"repository_write"}}}
	env.store.ProjectTrust = &models.CITrustSettings{RequiredReviews: &reviews}
	env.store.ActiveCIApprovals = []models.CIApproval{{PRNumber: 7, HeadSHA: vcsstarTestHead,
		Kind: models.CIApprovalKindAccept, Action: models.CIApprovalActionApproved, Person: "vcsstar/reviewer",
		Subjects: []string{"repository_write"}, Label: "crypto"}}
}

// A base push names the branch with the full ref, and VCSStar lists the open
// pull request with a full base ref. The pull request is evaluated again,
// with the short branch name.
func TestVCSStarWireFormBaseMove(t *testing.T) {
	env, fake := newWireVCSStarTestEnv(t)
	newBase := "b000000000000000000000000000000000000002"
	requireCryptoReview(env)
	fake.set(wirePR(vcsstarTestHead, vcsstarTestBase))
	w := env.deliver(t, "pr_opened", "opened", "test-secret", wirePRBody(t, "pr_opened", 19, vcsstarTestHead))
	require.Equal(t, http.StatusOK, w.Code)
	fake.assertReview(t, 1, vcsstarTestHead, vcsstarTestBase, "success", "No required review applies")

	moved := wirePR(vcsstarTestHead, newBase)
	moved.MergeBaseSha = strPtr("merge-base")
	fake.set(moved)
	body := vcsstarBody(t, map[string]any{"lane": "acme/app", "seq": 20, "kind": "push",
		"actor": map[string]any{"user_id": "m1", "domain": "example.com"},
		"repo":  map[string]any{"org": "acme", "name": "app"}, "payload": map[string]any{"type": "push", "ref": "refs/heads/main",
			"before": vcsstarTestBase, "after": newBase}})
	for _, delivery := range []string{"d-1", "d-2"} {
		w := env.deliver(t, "push", delivery, "test-secret", body)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	require.Len(t, env.store.events, 3, "the opening, the push, and one base move")
	fake.assertReview(t, 2, vcsstarTestHead, newBase, "success", "1 required review accepted")
	assert.Len(t, env.store.CreateJobCalls, 3)
	pr := env.store.events[2]
	assert.Equal(t, models.CIEventSourceBaseMoved, pr.Source)
	assert.Equal(t, "main", pr.Branch)
	assert.Equal(t, "feature", pr.Ref)
	assert.Equal(t, newBase, pr.BaseSHA)
	assert.Equal(t, vcsstarTestHead, pr.CommitSHA)
}

func TestVCSStarReviewsOnHeadMove(t *testing.T) {
	env, fake := newWireVCSStarTestEnv(t)
	requireCryptoReview(env)
	pr := wirePR(vcsstarTestHead, vcsstarTestBase)
	pr.MergeBaseSha = strPtr("merge-base")
	fake.set(pr)
	w := env.deliver(t, "pr_opened", "opened", "test-secret", wirePRBody(t, "pr_opened", 30, pr.HeadSha))
	require.Equal(t, http.StatusOK, w.Code)
	fake.assertReview(t, 1, pr.HeadSha, pr.BaseSha, "success", "1 required review accepted")

	pr.HeadSha = "a000000000000000000000000000000000000002"
	fake.set(pr)
	w = env.deliver(t, "pr_head_moved", "moved", "test-secret", wirePRBody(t, "pr_head_moved", 31, pr.HeadSha))
	require.Equal(t, http.StatusOK, w.Code)
	fake.assertReview(t, 2, pr.HeadSha, pr.BaseSha, "pending", "crypto (0 of 1)")
}

// The same pull request from GitHub and from VCSStar gives the same branch
// facts to the evaluator.
func TestVCSStarAndGitHubGiveTheSameBranchFacts(t *testing.T) {
	env, fake := newWireVCSStarTestEnv(t)
	fake.set(wirePR(vcsstarTestHead, vcsstarTestBase))
	w := env.deliver(t, "pr_opened", "d-1", "test-secret", wirePRBody(t, "pr_opened", 30, vcsstarTestHead))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, env.store.events, 1)

	gh := prWebhookEvent()
	require.NotNil(t, gh.PullRequest)
	star := env.store.events[0]
	assert.Equal(t, gh.PullRequest.BaseRef, star.Branch)
	assert.Equal(t, gh.PullRequest.HeadRef, star.Ref)
}

package vcs

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	rpctransport "github.com/catalystcommunity/csilgen/transports/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	api "github.com/catalystcommunity/vcsstar/clients/go"
)

// fakeVCSStar is a VCSStar CSIL-RPC server with fixed data.
type fakeVCSStar struct {
	mu       sync.Mutex
	prs      map[uint64]api.PullRequest
	comments []api.Comment
	reviews  []api.Review
	statuses []api.SetStatusRequest
	auth     []string
	calls    []string
}

func strp(s string) *string { return &s }

func (f *fakeVCSStar) serve(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req, err := rpctransport.DecodeRpcRequest(body)
		require.NoError(t, err)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, req.Service+"/"+req.Op)
		if req.Auth != nil {
			f.auth = append(f.auth, *req.Auth)
		}
		reply := func(variant string, payload []byte, err error) {
			require.NoError(t, err)
			out, err := rpctransport.NewRpcResponseOk(variant, payload).Encode()
			require.NoError(t, err)
			_, _ = w.Write(out)
		}
		notFound := func() {
			payload, err := api.EncodeServiceError(api.ServiceError{Code: 20, Message: "not found"})
			reply("ServiceError", payload, err)
		}
		switch req.Service + "/" + req.Op {
		case "Repos/get":
			in, err := api.DecodeGetRepoRequest(req.Payload)
			require.NoError(t, err)
			payload, err := api.EncodeRepo(api.Repo{Org: in.Repo.Org, Name: in.Repo.Name, VcsType: "git", Visibility: "public",
				DefaultBranch: "main", HttpsUrl: "https://vcsstar.test/" + in.Repo.Org + "/" + in.Repo.Name + ".git"})
			reply("Repo", payload, err)
		case "PullRequests/get":
			in, err := api.DecodePrRef(req.Payload)
			require.NoError(t, err)
			pr, ok := f.prs[in.Number]
			if !ok {
				notFound()
				return
			}
			payload, err := api.EncodePullRequest(pr)
			reply("PullRequest", payload, err)
		case "PullRequests/list":
			var list api.PrPage
			for _, pr := range f.prs {
				list.PullRequests = append(list.PullRequests, pr)
			}
			payload, err := api.EncodePrPage(list)
			reply("PrPage", payload, err)
		case "PullRequests/list-comments":
			payload, err := api.EncodeListCommentsResponse(api.ListCommentsResponse{Comments: f.comments})
			reply("ListCommentsResponse", payload, err)
		case "PullRequests/list-reviews":
			payload, err := api.EncodeListReviewsResponse(api.ListReviewsResponse{Reviews: f.reviews})
			reply("ListReviewsResponse", payload, err)
		case "PullRequests/comment":
			in, err := api.DecodeCommentRequest(req.Payload)
			require.NoError(t, err)
			comment := api.Comment{Id: fmt.Sprintf("c-%d", len(f.comments)+1), Number: in.Number, Body: in.Body,
				Author: api.Identity{UserId: "reactorcide", Domain: "svc.vcsstar.test"}}
			f.comments = append(f.comments, comment)
			payload, err := api.EncodeComment(comment)
			reply("Comment", payload, err)
		case "PullRequests/edit-comment":
			in, err := api.DecodeEditCommentRequest(req.Payload)
			require.NoError(t, err)
			for i := range f.comments {
				if f.comments[i].Id == in.CommentId {
					f.comments[i].Body = in.Body
					payload, err := api.EncodeComment(f.comments[i])
					reply("Comment", payload, err)
					return
				}
			}
			notFound()
		case "Statuses/set":
			in, err := api.DecodeSetStatusRequest(req.Payload)
			require.NoError(t, err)
			f.statuses = append(f.statuses, in)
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

func newFakeVCSStarClient(t *testing.T, f *fakeVCSStar) *VCSStarClient {
	t.Helper()
	server := f.serve(t)
	t.Cleanup(server.Close)
	client, err := NewVCSStarClient(Config{BaseURL: server.URL, Token: "vcs_test_token", AllowInsecureTransport: true})
	require.NoError(t, err)
	return client
}

func samplePR(number uint64, head string) api.PullRequest {
	return api.PullRequest{Repo: api.RepoRef{Org: "acme", Name: "app"}, Number: number, Title: "Change",
		Author: api.Identity{UserId: "u1", Domain: "example.com", Handle: strp("alice")}, State: "open",
		// The VCSStar wire form names branches with the full ref.
		BaseRef: "refs/heads/main", Head: api.PrHead{Repo: api.RepoRef{Org: "acme", Name: "app"}, Ref: "refs/heads/feature"},
		BaseSha: "b000000000000000000000000000000000000001", HeadSha: head, Mergeable: "clean"}
}

func signVCSStar(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestValidateVCSStarSignature(t *testing.T) {
	body := []byte(`{"lane":"acme/app","seq":1,"kind":"push"}`)
	assert.NoError(t, ValidateVCSStarSignature(body, signVCSStar("s3cret", body), "s3cret"))
	// The prefix in the VCSStar plan is also accepted.
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write(body)
	assert.NoError(t, ValidateVCSStarSignature(body, "hmac-sha256="+hex.EncodeToString(mac.Sum(nil)), "s3cret"))

	assert.Error(t, ValidateVCSStarSignature(body, signVCSStar("other", body), "s3cret"))
	assert.Error(t, ValidateVCSStarSignature(append(body, ' '), signVCSStar("s3cret", body), "s3cret"))
	assert.Error(t, ValidateVCSStarSignature(body, "", "s3cret"))
	assert.Error(t, ValidateVCSStarSignature(body, "sha256=zz", "s3cret"))
	// An empty secret never validates, also against a signature made with it.
	assert.Error(t, ValidateVCSStarSignature(body, signVCSStar("", body), ""))
}

func TestGenericEventFromVCSStar(t *testing.T) {
	assert.Equal(t, EventPush, GenericEventFromVCSStar("push", "refs/heads/main"))
	assert.Equal(t, EventTagCreated, GenericEventFromVCSStar("tag_create", "refs/tags/v1"))
	assert.Equal(t, EventPullRequestOpened, GenericEventFromVCSStar("pr_opened", ""))
	assert.Equal(t, EventPullRequestOpened, GenericEventFromVCSStar("pr_reopened", ""))
	assert.Equal(t, EventPullRequestUpdated, GenericEventFromVCSStar("pr_head_moved", ""))
	assert.Equal(t, EventPullRequestUpdated, GenericEventFromVCSStar("pr_retargeted", ""))
	assert.Equal(t, EventPullRequestMerged, GenericEventFromVCSStar("pr_merged", ""))
	assert.Equal(t, EventPullRequestClosed, GenericEventFromVCSStar("pr_closed", ""))
	assert.Equal(t, EventUnknown, GenericEventFromVCSStar("status_set", ""))
	assert.False(t, VCSStarKindTriggers("status_set"))
	assert.False(t, VCSStarKindTriggers("pr_comment"))
	for _, kind := range []string{"pr_converted_to_draft", "pr_labeled", "pr_unlabeled", "pr_assigned", "pr_unassigned", "pr_review_requested", "pr_review_request_removed"} {
		assert.False(t, VCSStarKindTriggers(kind), kind)
		assert.Equal(t, EventUnknown, GenericEventFromVCSStar(kind, ""), kind)
	}
}

func TestVCSStarActorLogin(t *testing.T) {
	assert.Equal(t, "github/todpunk", VCSStarActorLogin("8f0c", "github.com", "todpunk"))
	assert.Equal(t, "u1@example.com", VCSStarActorLogin("u1", "example.com", "alice"))
	// A shadow identity with the placeholder handle is not a GitHub login.
	assert.Equal(t, "8f0c@github.com", VCSStarActorLogin("8f0c", "github.com", "github-user"))
	assert.Equal(t, "", VCSStarActorLogin("", "example.com", "alice"))

	provider, login := CanonicalActor(VCSStar, "github/todpunk")
	assert.Equal(t, GitHub, provider)
	assert.Equal(t, "todpunk", login)
	provider, login = CanonicalActor(VCSStar, "u1@example.com")
	assert.Equal(t, VCSStar, provider)
	assert.Equal(t, "u1@example.com", login)
	// Only a VCSStar login is mapped.
	provider, login = CanonicalActor(GitHub, "github/x")
	assert.Equal(t, GitHub, provider)
	assert.Equal(t, "github/x", login)
}

func TestVCSStarReplayKey(t *testing.T) {
	ev := &VCSStarEvent{Lane: "acme/app", Seq: 42}
	assert.Equal(t, "vcsstar:vcsstar.test:acme/app:42", ev.ReplayKey("VCSStar.Test"))
}

func TestResolveVCSStarPullRequestEvent(t *testing.T) {
	head := "a000000000000000000000000000000000000001"
	f := &fakeVCSStar{prs: map[uint64]api.PullRequest{7: samplePR(7, head)}}
	client := newFakeVCSStarClient(t, f)
	ev := &VCSStarEvent{Lane: "acme/app", Seq: 3, Kind: "pr_opened",
		Actor: &VCSStarIdentity{UserID: "8f0c", Domain: "github.com", Handle: "todpunk"},
		Repo:  &VCSStarRepoRef{Org: "acme", Name: "app"}, Payload: VCSStarPayload{Type: "pull_request", Number: 7, HeadSHA: head}}

	event, err := client.ResolveEvent(context.Background(), ev, VCSStarResolveOptions{})
	require.NoError(t, err)
	require.NotNil(t, event.PullRequest)
	assert.False(t, event.PullRequest.Draft, "older servers omit the draft field")
	assert.Equal(t, VCSStar, event.Provider)
	assert.Equal(t, EventPullRequestOpened, event.GenericEvent)
	assert.Equal(t, "acme/app", event.Repository.FullName)
	assert.Equal(t, "https://vcsstar.test/acme/app.git", event.Repository.CloneURL)
	assert.Equal(t, head, event.PullRequest.HeadSHA)
	assert.Equal(t, "b000000000000000000000000000000000000001", event.PullRequest.BaseSHA)
	assert.Equal(t, "main", event.PullRequest.BaseRef)
	assert.Equal(t, "feature", event.PullRequest.HeadRef)
	assert.Equal(t, "u1@example.com", event.PullRequest.AuthorLogin)
	assert.Equal(t, "github/todpunk", event.SenderLogin)
	assert.Nil(t, event.PullRequest.HeadRepository)
	require.NotEmpty(t, f.auth)
	assert.Equal(t, "vcs_test_token", f.auth[0])

	// The mirror checkout replaces the base clone URL only.
	event, err = client.ResolveEvent(context.Background(), ev, VCSStarResolveOptions{CheckoutURL: "https://github.com/acme/app.git"})
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/acme/app.git", event.Repository.CloneURL)
}

func TestResolveVCSStarPullRequestEventRefusesAMovedHead(t *testing.T) {
	f := &fakeVCSStar{prs: map[uint64]api.PullRequest{7: samplePR(7, "a000000000000000000000000000000000000002")}}
	client := newFakeVCSStarClient(t, f)
	ev := &VCSStarEvent{Lane: "acme/app", Seq: 3, Kind: "pr_head_moved", Repo: &VCSStarRepoRef{Org: "acme", Name: "app"},
		Payload: VCSStarPayload{Number: 7, HeadSHA: "a000000000000000000000000000000000000001"}}
	_, err := client.ResolveEvent(context.Background(), ev, VCSStarResolveOptions{})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrVCSStarHeadMoved))
}

func TestResolveVCSStarForkPullRequest(t *testing.T) {
	head := "a000000000000000000000000000000000000001"
	pr := samplePR(9, head)
	pr.Head = api.PrHead{Repo: api.RepoRef{Org: "bob", Name: "app"}, Ref: "refs/heads/fix"}
	f := &fakeVCSStar{prs: map[uint64]api.PullRequest{9: pr}}
	client := newFakeVCSStarClient(t, f)
	ev := &VCSStarEvent{Lane: "acme/app", Seq: 4, Kind: "pr_opened", Repo: &VCSStarRepoRef{Org: "acme", Name: "app"},
		Payload: VCSStarPayload{Number: 9, HeadSHA: head}}
	event, err := client.ResolveEvent(context.Background(), ev, VCSStarResolveOptions{CheckoutURL: "https://github.com/acme/app.git"})
	require.NoError(t, err)
	require.NotNil(t, event.PullRequest.HeadRepository)
	// The fork is application code; it is cloned from VCSStar. The base (the
	// trusted CI) uses the checkout URL.
	assert.Equal(t, "bob/app", event.PullRequest.HeadRepository.FullName)
	assert.Equal(t, "https://vcsstar.test/bob/app.git", event.PullRequest.HeadRepository.CloneURL)
	assert.Equal(t, "https://github.com/acme/app.git", event.Repository.CloneURL)
	assert.Equal(t, "fork", event.ActorFacts().HeadRelation)
	assert.Equal(t, "fix", event.PullRequest.HeadRef)
}

func TestResolveVCSStarMergedPullRequestNeedsMergedCommit(t *testing.T) {
	head := "a000000000000000000000000000000000000001"
	pr := samplePR(5, head)
	pr.State = "merged"
	f := &fakeVCSStar{prs: map[uint64]api.PullRequest{5: pr}}
	client := newFakeVCSStarClient(t, f)
	ev := &VCSStarEvent{Lane: "acme/app", Seq: 8, Kind: "pr_merged", Repo: &VCSStarRepoRef{Org: "acme", Name: "app"},
		Payload: VCSStarPayload{Number: 5, HeadSHA: head}}
	_, err := client.ResolveEvent(context.Background(), ev, VCSStarResolveOptions{})
	require.Error(t, err, "a merge without a merged commit cannot schedule a release")

	pr.MergedCommit = strp("c000000000000000000000000000000000000001")
	f.prs[5] = pr
	event, err := client.ResolveEvent(context.Background(), ev, VCSStarResolveOptions{})
	require.NoError(t, err)
	assert.Equal(t, EventPullRequestMerged, event.GenericEvent)
	assert.True(t, event.PullRequest.Merged)
	assert.Equal(t, "c000000000000000000000000000000000000001", event.PullRequest.MergeSHA)
}

func TestResolveVCSStarPush(t *testing.T) {
	client := newFakeVCSStarClient(t, &fakeVCSStar{})
	ev := &VCSStarEvent{Lane: "acme/app", Seq: 10, Kind: "push", Actor: &VCSStarIdentity{UserID: "u1", Domain: "example.com"},
		Repo: &VCSStarRepoRef{Org: "acme", Name: "app"},
		Payload: VCSStarPayload{Type: "push", Ref: "refs/heads/main", Before: "1111111111111111111111111111111111111111",
			After: "2222222222222222222222222222222222222222", Commits: []VCSStarCommit{{ID: "2222222222222222222222222222222222222222", MessageHead: "fix: x"}}}}
	event, err := client.ResolveEvent(context.Background(), ev, VCSStarResolveOptions{})
	require.NoError(t, err)
	require.NotNil(t, event.Push)
	assert.Equal(t, EventPush, event.GenericEvent)
	assert.Equal(t, "2222222222222222222222222222222222222222", event.Push.After)
	assert.False(t, event.Push.Created)
	assert.Equal(t, "u1@example.com", event.SenderLogin)
	require.Len(t, event.Push.Commits, 1)

	ev.Kind, ev.Payload = "tag_create", VCSStarPayload{Type: "ref", Ref: "refs/tags/v1.0.0", After: "2222222222222222222222222222222222222222"}
	event, err = client.ResolveEvent(context.Background(), ev, VCSStarResolveOptions{})
	require.NoError(t, err)
	assert.Equal(t, EventTagCreated, event.GenericEvent)
	assert.True(t, event.Push.Created)

	ev.Kind = "status_set"
	event, err = client.ResolveEvent(context.Background(), ev, VCSStarResolveOptions{})
	require.NoError(t, err)
	assert.Nil(t, event, "a status starts nothing")
}

func TestResolveVCSStarCommentAndReview(t *testing.T) {
	f := &fakeVCSStar{
		comments: []api.Comment{{Id: "c-1", Number: 7, Author: api.Identity{UserId: "u2", Domain: "example.com"}, Body: "/reactorcide approve-ci"}},
		reviews: []api.Review{{Id: strp("r-1"), Number: 7, Reviewer: api.Identity{UserId: "9a", Domain: "github.com", Handle: strp("junipuff")},
			State: "approved", HeadSha: "a000000000000000000000000000000000000001"}},
	}
	client := newFakeVCSStarClient(t, f)
	repo := &VCSStarRepoRef{Org: "acme", Name: "app"}
	event, err := client.ResolveEvent(context.Background(), &VCSStarEvent{Lane: "acme/app", Seq: 11, Kind: "pr_comment", Repo: repo,
		Payload: VCSStarPayload{Number: 7, CommentID: "c-1"}}, VCSStarResolveOptions{})
	require.NoError(t, err)
	require.NotNil(t, event.IssueComment)
	assert.Equal(t, "/reactorcide approve-ci", event.IssueComment.Body)
	assert.Equal(t, "c-1", event.IssueComment.CommentKey)
	assert.Equal(t, "u2@example.com", event.SenderLogin, "the comment author, not the event actor")

	event, err = client.ResolveEvent(context.Background(), &VCSStarEvent{Lane: "acme/app", Seq: 12, Kind: "pr_review", Repo: repo,
		Payload: VCSStarPayload{Number: 7, ReviewID: "r-1"}}, VCSStarResolveOptions{})
	require.NoError(t, err)
	require.NotNil(t, event.PullRequestReview)
	assert.Equal(t, "approved", event.PullRequestReview.State)
	assert.Equal(t, "submitted", event.PullRequestReview.Action)
	assert.Equal(t, "github/junipuff", event.PullRequestReview.ReviewerLogin)
	assert.Equal(t, "r-1", event.PullRequestReview.ReviewKey)

	// A comment that is gone carries no command.
	event, err = client.ResolveEvent(context.Background(), &VCSStarEvent{Lane: "acme/app", Seq: 13, Kind: "pr_comment", Repo: repo,
		Payload: VCSStarPayload{Number: 7, CommentID: "deleted"}}, VCSStarResolveOptions{})
	require.NoError(t, err)
	assert.Nil(t, event)
}

func TestVCSStarUpdateCommitStatusCarriesTheTestedBase(t *testing.T) {
	f := &fakeVCSStar{}
	client := newFakeVCSStarClient(t, f)
	require.NoError(t, client.UpdateCommitStatus(context.Background(), "acme/app", StatusUpdate{
		SHA: "a000000000000000000000000000000000000001", State: StatusRunning, Context: "Reactorcide Checks",
		TargetURL: "https://ci.test/app/events/1", Description: "1 running",
		BaseSHA: "b000000000000000000000000000000000000001"}))
	require.NoError(t, client.UpdateCommitStatus(context.Background(), "acme/app", StatusUpdate{
		SHA: "a000000000000000000000000000000000000001", State: StatusCancelled, Context: "Reactorcide Jobs"}))
	require.Len(t, f.statuses, 2)
	first := f.statuses[0]
	assert.Equal(t, "acme", first.Repo.Org)
	assert.Equal(t, "app", first.Repo.Name)
	assert.Equal(t, "pending", first.State, "running maps to pending, as on GitHub")
	require.NotNil(t, first.BaseSha)
	assert.Equal(t, "b000000000000000000000000000000000000001", *first.BaseSha)
	require.NotNil(t, first.TargetUrl)
	assert.Equal(t, "https://ci.test/app/events/1", *first.TargetUrl)
	assert.Equal(t, "error", f.statuses[1].State, "cancelled maps to error, as on GitHub")
	assert.Nil(t, f.statuses[1].BaseSha)
}

func TestVCSStarListOpenPullRequestsFiltersTheBase(t *testing.T) {
	other := samplePR(2, "a000000000000000000000000000000000000002")
	other.BaseRef = "refs/heads/release"
	f := &fakeVCSStar{prs: map[uint64]api.PullRequest{1: samplePR(1, "a000000000000000000000000000000000000001"), 2: other}}
	client := newFakeVCSStarClient(t, f)
	prs, err := client.ListOpenPullRequests(context.Background(), "acme/app", "refs/heads/main")
	require.NoError(t, err)
	require.Len(t, prs, 1)
	assert.Equal(t, 1, prs[0].Number)
}

func TestVCSStarReportComment(t *testing.T) {
	f := &fakeVCSStar{}
	client := newFakeVCSStarClient(t, f)
	ctx := context.Background()
	marker := "<!-- reactorcide:report:v1 -->"

	id, body, err := client.ReadPRReportComment(ctx, "acme/app", 7, "", marker)
	require.NoError(t, err)
	assert.Empty(t, id)
	assert.Empty(t, body)

	id, err = client.WritePRReportComment(ctx, "acme/app", 7, "", marker+" first")
	require.NoError(t, err)
	require.NotEmpty(t, id)
	again, err := client.WritePRReportComment(ctx, "acme/app", 7, id, marker+" second")
	require.NoError(t, err)
	assert.Equal(t, id, again, "an edit keeps the comment")
	require.Len(t, f.comments, 1)

	readID, readBody, err := client.ReadPRReportComment(ctx, "acme/app", 7, "", marker)
	require.NoError(t, err)
	assert.Equal(t, id, readID)
	assert.Equal(t, marker+" second", readBody)

	// A deleted comment is posted again.
	f.comments = nil
	newID, err := client.WritePRReportComment(ctx, "acme/app", 7, id, marker+" third")
	require.NoError(t, err)
	assert.NotEmpty(t, newID)
	require.Len(t, f.comments, 1)

	require.NoError(t, client.UpsertPRCommentByMarker(ctx, "acme/app", 7, marker, marker+" fourth"))
	require.Len(t, f.comments, 1)
	assert.Equal(t, marker+" fourth", f.comments[0].Body)
}

// TestVCSStarPullRequestRefsMatchShortBranchFilters uses the VCSStar wire form
// (full refs) for each pull request event and checks that a project that names
// only "main" selects the event, as it does for the same GitHub event.
func TestVCSStarPullRequestRefsMatchShortBranchFilters(t *testing.T) {
	head := "a000000000000000000000000000000000000001"
	project := &models.Project{Enabled: true, TargetBranches: []string{"main"},
		AllowedEventTypes: []string{"pull_request_opened", "pull_request_updated", "pull_request_merged"}}
	for _, kind := range []string{"pr_opened", "pr_reopened", "pr_head_moved", "pr_retargeted", "pr_merged"} {
		t.Run(kind, func(t *testing.T) {
			pr := samplePR(7, head)
			if kind == "pr_merged" {
				pr.State, pr.MergedCommit = "merged", strp("c000000000000000000000000000000000000001")
			}
			f := &fakeVCSStar{prs: map[uint64]api.PullRequest{7: pr}}
			client := newFakeVCSStarClient(t, f)
			ev := &VCSStarEvent{Lane: "acme/app", Seq: 3, Kind: kind, Repo: &VCSStarRepoRef{Org: "acme", Name: "app"},
				Payload: VCSStarPayload{Type: "pull_request", Number: 7, HeadSHA: head, BaseRef: "refs/heads/main"}}
			event, err := client.ResolveEvent(context.Background(), ev, VCSStarResolveOptions{})
			require.NoError(t, err)
			require.NotNil(t, event.PullRequest)
			assert.Equal(t, "main", event.PullRequest.BaseRef)
			assert.Equal(t, "feature", event.PullRequest.HeadRef)
			assert.Equal(t, head, event.PullRequest.HeadSHA, "the revision is not changed")
			assert.True(t, project.ShouldProcessEvent(string(event.GenericEvent), event.PullRequest.BaseRef))

			github := &PullRequestInfo{BaseRef: "main", HeadRef: "feature"}
			assert.Equal(t, project.ShouldProcessEvent(string(event.GenericEvent), github.BaseRef),
				project.ShouldProcessEvent(string(event.GenericEvent), event.PullRequest.BaseRef))
		})
	}
	other := &models.Project{Enabled: true, TargetBranches: []string{"release"}, AllowedEventTypes: []string{"pull_request_opened"}}
	f := &fakeVCSStar{prs: map[uint64]api.PullRequest{7: samplePR(7, head)}}
	event, err := newFakeVCSStarClient(t, f).ResolveEvent(context.Background(), &VCSStarEvent{Lane: "acme/app", Seq: 4,
		Kind: "pr_opened", Repo: &VCSStarRepoRef{Org: "acme", Name: "app"}, Payload: VCSStarPayload{Number: 7, HeadSHA: head}},
		VCSStarResolveOptions{})
	require.NoError(t, err)
	assert.False(t, other.ShouldProcessEvent(string(event.GenericEvent), event.PullRequest.BaseRef))
}

func TestVCSStarBranchName(t *testing.T) {
	assert.Equal(t, "main", VCSStarBranchName("refs/heads/main"))
	assert.Equal(t, "main", VCSStarBranchName("main"))
	assert.Equal(t, "feature/x", VCSStarBranchName("refs/heads/feature/x"))
	assert.Equal(t, "refs/tags/v1", VCSStarBranchName("refs/tags/v1"))
}

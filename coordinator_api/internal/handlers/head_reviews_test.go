package handlers

import (
	"context"
	"testing"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/approvals"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/vcs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowFilesClient lists the files only when the test lets it.
type slowFilesClient struct {
	*resolvingVCSClient
	release chan struct{}
	calls   int
}

func (c *slowFilesClient) ListPRFiles(ctx context.Context, _ string, _ *vcs.PullRequestInfo) ([]string, error) {
	c.calls++
	select {
	case <-c.release:
		return c.files, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// The review state of a large pull request is pending first, and complete
// later, although the first request ended.
func TestHeadReviewsWithin_SlowFiles(t *testing.T) {
	h := newApprovalHarness(t, map[string][]string{"todpunk": {"repository_write"}})
	reviews := []models.RequiredReview{{ID: "trust-anchors", Paths: []string{"crypto/**"}, Accept: []string{"vcs_user:github/todpunk"}}}
	h.store.ProjectTrust = &models.CITrustSettings{RequiredReviews: &reviews}
	h.client.files = []string{"docs/readme.md"}
	slow := &slowFilesClient{resolvingVCSClient: h.client, release: make(chan struct{})}
	h.handler.AddVCSClient(vcs.GitHub, slow)

	ctx, end := context.WithCancel(context.Background())
	got, pending, err := h.handler.HeadReviewsWithin(ctx, h.project, 42, 100*time.Millisecond)
	require.NoError(t, err)
	end()
	require.True(t, pending)
	assert.Equal(t, "head123", got.HeadSHA, "the head is known before the files are")
	assert.Empty(t, got.State)

	close(slow.release)
	got, pending, err = h.handler.HeadReviewsWithin(context.Background(), h.project, 42, 5*time.Second)
	require.NoError(t, err)
	require.False(t, pending)
	assert.Equal(t, 1, slow.calls, "the second request shares the first evaluation")
	require.Len(t, got.Reviews, 1)
	assert.False(t, got.Reviews[0].Applies)
	assert.Equal(t, string(vcs.StatusSuccess), got.State)

	// The result was used: the next request reads the state again.
	h.client.files = []string{"crypto/keys.rs"}
	got, _, err = h.handler.HeadReviewsWithin(context.Background(), h.project, 42, 5*time.Second)
	require.NoError(t, err)
	assert.True(t, got.Reviews[0].Applies)
}

// A command drops an evaluation from before it.
func TestExecute_ForgetsReviewsEvaluation(t *testing.T) {
	h := newApprovalHarness(t, map[string][]string{"todpunk": {"repository_write"}})
	key := reviewsFlightKey(h.project, 42)
	h.handler.reviews.items = map[string]*reviewsFlight{key: {done: make(chan struct{})}}
	_, err := h.handler.Execute(context.Background(), approvals.Request{Project: h.project, PRNumber: 42,
		Command: approvals.Command{Name: approvals.CommandAccept}, Channel: models.CIApprovalChannelAPI, Login: "todpunk"})
	require.NoError(t, err)
	assert.NotContains(t, h.handler.reviews.items, key)
}

// Only VCSStar file lists are kept, and only for the same base and head.
func TestChangedPaths_Cache(t *testing.T) {
	h := newApprovalHarness(t, nil)
	h.client.files = []string{"a"}
	client := &slowFilesClient{resolvingVCSClient: h.client, release: make(chan struct{})}
	close(client.release)
	list := func(provider vcs.Provider, base, head string) {
		_, err := h.handler.changedPaths(context.Background(), client, &prTarget{Provider: provider, Repo: "o/r", CloneURL: "u",
			PR: &vcs.PullRequestInfo{Number: 1, BaseSHA: base, HeadSHA: head}})
		require.NoError(t, err)
	}
	list(vcs.VCSStar, "b1", "h1")
	list(vcs.VCSStar, "b1", "h1")
	assert.Equal(t, 1, client.calls)
	list(vcs.VCSStar, "b2", "h1")
	list(vcs.VCSStar, "b1", "h2")
	assert.Equal(t, 3, client.calls)
	list(vcs.GitHub, "b1", "h1")
	list(vcs.GitHub, "b1", "h1")
	assert.Equal(t, 5, client.calls)
}

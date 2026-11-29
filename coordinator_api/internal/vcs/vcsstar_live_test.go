package vcs

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestVCSStarLiveReadOnly checks the contract subset against a real VCSStar
// instance with read-only calls and no token. It runs only when
// REACTORCIDE_TEST_VCSSTAR_URL and REACTORCIDE_TEST_VCSSTAR_REPO (org/name of
// a public repository) are set.
func TestVCSStarLiveReadOnly(t *testing.T) {
	base, repo := os.Getenv("REACTORCIDE_TEST_VCSSTAR_URL"), os.Getenv("REACTORCIDE_TEST_VCSSTAR_REPO")
	if base == "" || repo == "" {
		t.Skip("REACTORCIDE_TEST_VCSSTAR_URL and REACTORCIDE_TEST_VCSSTAR_REPO are not set")
	}
	client, err := NewVCSStarClient(Config{BaseURL: base})
	require.NoError(t, err)
	ctx := context.Background()

	info, err := client.ServerInfo(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, info.InstanceDomain)
	t.Logf("instance %s, version %s, identity %s", info.InstanceDomain, info.Version, info.InstanceIdentity)

	ref, err := vcsstarRepoRef(repo)
	require.NoError(t, err)
	r, err := client.getRepo(ctx, ref.Org, ref.Name)
	require.NoError(t, err)
	t.Logf("repository %s/%s default branch %s, clone %s", r.Org, r.Name, r.DefaultBranch, r.HttpsUrl)

	prs, err := client.ListOpenPullRequests(ctx, repo, r.DefaultBranch)
	require.NoError(t, err)
	t.Logf("%d open pull requests into %s", len(prs), r.DefaultBranch)
	for _, pr := range prs {
		got, err := client.GetPRInfo(ctx, repo, pr.Number)
		require.NoError(t, err)
		require.Equal(t, pr.HeadSHA, got.HeadSHA)
		t.Logf("#%d head %s base %s author %s", got.Number, got.HeadSHA, got.BaseSHA, got.AuthorLogin)
		break
	}
}

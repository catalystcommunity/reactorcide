package test

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/postgres_store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/vcs"
)

// A push and a merged pull request build the same commit. The commit's one
// "Reactorcide Checks" status shows the worst result of the two, in either
// publish order and across replicas, and each event keeps its own result.
func TestCIEventChecks_PushDoesNotHideFailedRelease(t *testing.T) {
	ctx := context.Background()
	events := ciEventStore(t)
	owner := createTestUser(t)
	project := createTestProject(t, owner.UserID, "https://example.invalid/"+uniqueName("repo"), false)
	cleanupProjectEvents(t, project.ProjectID)
	sha := "c0ffee" + uniqueName("sha")

	record := func(eventType string, pr *int) string {
		event := newTestCIEvent(project, uniqueName("delivery"), uniqueName("semantic"))
		event.EventType, event.PRNumber, event.CommitSHA = eventType, pr, sha
		recorded, _, err := events.RecordCIEvent(ctx, event)
		require.NoError(t, err)
		require.NoError(t, events.SetCIEventStatus(ctx, recorded.EventID, models.CIEventStatusEvaluated))
		return recorded.EventID
	}
	addWorkflow := func(eventID, name, status string) string {
		id := eventID
		wf := &models.WorkflowInstance{UserID: owner.UserID, OrgID: project.OrgID, ProjectID: &project.ProjectID,
			Name: name, Status: status, QueueName: "reactorcide-jobs", EventID: &id}
		require.NoError(t, postgres_store.PostgresStore.CreateWorkflowInstance(ctx, wf))
		return wf.WorkflowID
	}
	pr := 67
	staleMerge := record("pull_request_merged", &pr)
	merge := record("pull_request_merged", &pr)
	push := record("push", nil)
	other := createTestProject(t, owner.UserID, "https://example.invalid/"+uniqueName("repo"), false)
	cleanupProjectEvents(t, other.ProjectID)
	otherEvent := newTestCIEvent(other, uniqueName("delivery"), uniqueName("semantic"))
	otherEvent.CommitSHA = sha
	_, _, err := events.RecordCIEvent(ctx, otherEvent)
	require.NoError(t, err)

	peers, ok := store.AppStore.(store.CIEventCommitPeersStore)
	require.True(t, ok)
	checks := store.AppStore.(store.CIEventChecksStore)
	list := func(eventID string) []string {
		var ids []string
		require.NoError(t, checks.WithCIEventChecksLock(ctx, eventID, func(ctx context.Context) error {
			found, err := peers.ListCommitPeerCIEvents(ctx, eventID)
			for _, event := range found {
				ids = append(ids, event.EventID)
			}
			return err
		}))
		return ids
	}
	require.Equal(t, []string{merge}, list(push), "the newest merge event only; not other projects")
	require.Equal(t, []string{push}, list(merge))
	require.Equal(t, []string{push}, list(staleMerge))

	releaseWorkflow := addWorkflow(merge, "release", "failed")
	addWorkflow(push, "main", "success")

	client := &countingStatusClient{}
	replicas := make([]*vcs.JobStatusUpdater, 3)
	for i := range replicas {
		replicas[i] = vcs.NewJobStatusUpdater()
		replicas[i].SetStore(store.AppStore)
		replicas[i].SetBaseURL("https://ci.example")
		replicas[i].AddVCSClient(vcs.GitHub, client)
	}
	// The release fails first, and the push passes after it: the last
	// publish must still show the failure.
	require.NoError(t, replicas[0].PublishEventChecks(ctx, merge))
	require.NoError(t, replicas[1].PublishEventChecks(ctx, push))
	// Concurrent recomputes on several replicas keep it.
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			eventID := push
			if i%2 == 0 {
				eventID = merge
			}
			require.NoError(t, replicas[i%len(replicas)].PublishEventChecks(ctx, eventID))
		}(i)
	}
	wg.Wait()

	updates := client.snapshot()
	require.NotEmpty(t, updates)
	last := updates[len(updates)-1]
	require.Equal(t, vcs.StatusFailure, last.State, "the successful push must not hide the failed release")
	require.Equal(t, "https://ci.example/app/workflows/"+releaseWorkflow, last.TargetURL)

	stored, err := events.GetCIEvent(ctx, push)
	require.NoError(t, err)
	require.Equal(t, "success", stored.ChecksState, "the push event keeps its own result")
	stored, err = events.GetCIEvent(ctx, merge)
	require.NoError(t, err)
	require.Equal(t, "failure", stored.ChecksState)
}

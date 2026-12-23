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

func TestCIEventChecks_PushRefScopeRecoversCurrentPR(t *testing.T) {
	ctx := context.Background()
	events := ciEventStore(t)
	owner := createTestUser(t)
	project := createTestProject(t, owner.UserID, "https://example.invalid/"+uniqueName("repo"), false)
	cleanupProjectEvents(t, project.ProjectID)
	checks := store.AppStore.(store.CIEventChecksStore)
	client := &countingStatusClient{}
	updater := vcs.NewJobStatusUpdater()
	updater.SetStore(store.AppStore)
	updater.AddVCSClient(vcs.GitHub, client)
	number := 35
	record := func(pr bool, workflowStatus string) string {
		ev := newTestCIEvent(project, uniqueName("delivery"), uniqueName("semantic"))
		ev.Ref, ev.Branch = "refs/heads/topic", "topic"
		if pr {
			ev.EventType, ev.PRNumber, ev.Branch = "pull_request_updated", &number, "main"
		}
		saved, _, err := events.RecordCIEvent(ctx, ev)
		require.NoError(t, err)
		require.NoError(t, events.SetCIEventStatus(ctx, saved.EventID, models.CIEventStatusEvaluated))
		if !pr {
			require.NoError(t, checks.SetCIEventPolicyViolationCount(ctx, saved.EventID, 1))
		}
		if pr {
			wf := &models.WorkflowInstance{UserID: owner.UserID, OrgID: project.OrgID, ProjectID: &project.ProjectID, Name: "pr", Status: workflowStatus, QueueName: "reactorcide-jobs", EventID: &saved.EventID}
			require.NoError(t, postgres_store.PostgresStore.CreateWorkflowInstance(ctx, wf))
		}
		return saved.EventID
	}
	publish := func(id string) {
		require.NoError(t, updater.PublishEventChecks(ctx, id))
	}
	lastState := func() vcs.StatusState {
		updates := client.snapshot()
		require.NotEmpty(t, updates)
		return updates[len(updates)-1].State
	}
	push := record(false, "")
	publish(push)
	publish(record(true, "success"))
	require.Equal(t, vcs.StatusFailure, lastState(), "the default includes the refused push")
	project.PushRefs = []string{"refs/heads/main"}
	require.NoError(t, store.AppStore.UpdateProject(ctx, project))
	for _, pushFirst := range []bool{true, false} {
		for workflowStatus, want := range map[string]vcs.StatusState{"success": vcs.StatusSuccess, "failed": vcs.StatusFailure} {
			if pushFirst {
				publish(push)
			}
			publish(record(true, workflowStatus))
			if !pushFirst {
				publish(push)
			}
			require.Equal(t, want, lastState())
		}
	}
	stored, err := events.GetCIEvent(ctx, push)
	require.NoError(t, err)
	require.Equal(t, 1, stored.PolicyViolationCount)
	require.Equal(t, string(vcs.StatusFailure), stored.ChecksState)
}

// Two tags of one commit are two releases. The commit status shows the worst
// of them, in both delivery orders, and each tag event keeps its own result.
func TestCIEventChecks_TagsOfOneCommit(t *testing.T) {
	ctx := context.Background()
	events := ciEventStore(t)
	owner := createTestUser(t)
	for _, releaseFirst := range []bool{true, false} {
		project := createTestProject(t, owner.UserID, "https://example.invalid/"+uniqueName("repo"), false)
		cleanupProjectEvents(t, project.ProjectID)
		client := &countingStatusClient{}
		updater := vcs.NewJobStatusUpdater()
		updater.SetStore(store.AppStore)
		updater.SetBaseURL("https://ci.example")
		updater.AddVCSClient(vcs.GitHub, client)
		sha := uniqueName("sha")
		record := func(tag string) string {
			event := newTestCIEvent(project, uniqueName("delivery"), uniqueName("semantic"))
			event.EventType, event.Ref, event.Branch, event.CommitSHA = "tag_created", "refs/tags/"+tag, tag, sha
			saved, _, err := events.RecordCIEvent(ctx, event)
			require.NoError(t, err)
			require.NoError(t, events.SetCIEventStatus(ctx, saved.EventID, models.CIEventStatusEvaluated))
			return saved.EventID
		}
		var server, website string
		if releaseFirst {
			server = record("server/v1")
			website = record("website/v1")
		} else {
			website = record("website/v1")
			server = record("server/v1")
		}
		release := &models.WorkflowInstance{UserID: owner.UserID, OrgID: project.OrgID, ProjectID: &project.ProjectID,
			Name: "release", Status: "running", QueueName: "reactorcide-jobs", EventID: &server}
		require.NoError(t, postgres_store.PostgresStore.CreateWorkflowInstance(ctx, release))

		check := func(want vcs.StatusState) {
			t.Helper()
			for _, order := range [][]string{{server, website}, {website, server}} {
				for _, id := range order {
					require.NoError(t, updater.PublishEventChecks(ctx, id))
				}
			}
			updates := client.snapshot()
			require.NotEmpty(t, updates)
			require.Equal(t, want, updates[len(updates)-1].State, "release first: %v", releaseFirst)
			stored, err := events.GetCIEvent(ctx, server)
			require.NoError(t, err)
			require.Equal(t, string(want), stored.ChecksState)
			stored, err = events.GetCIEvent(ctx, website)
			require.NoError(t, err)
			require.Equal(t, "success", stored.ChecksState, "the website tag ran nothing")
		}
		check(vcs.StatusPending)
		release.Status = "failed"
		require.NoError(t, postgres_store.PostgresStore.UpdateWorkflowInstance(ctx, release))
		check(vcs.StatusFailure)

		// A rerun of the same tag replaces the failed event of that tag.
		failed := server
		server = record("server/v1")
		newest, err := store.AppStore.(store.CIEventSupersedeStore).NewestCIEventForCommit(ctx, failed)
		require.NoError(t, err)
		require.Equal(t, server, newest)
		check(vcs.StatusSuccess)
	}
}

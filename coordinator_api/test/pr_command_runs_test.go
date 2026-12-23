package test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/approvals"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/corndogs"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/handlers"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/jobcontrol"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/postgres_store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/vcs"
)

// slowVCSClient is a provider that answers only when the test lets it.
type slowVCSClient struct {
	*commandVCSClient
	release chan struct{}
}

func (c *slowVCSClient) GetPRInfo(ctx context.Context, repo string, prNumber int) (*vcs.PullRequestInfo, error) {
	select {
	case <-c.release:
		return c.commandVCSClient.GetPRInfo(ctx, repo, prNumber)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// committedRetryFixture is a pull request head with one failed workflow job.
// It is committed, not in a transaction: these tests use the locks and the
// visibility of more than one connection.
func committedRetryFixture(t *testing.T) (*models.Project, string) {
	t.Helper()
	initTestDB()
	require.NoError(t, initErr)
	ctx := context.Background()
	ps := postgres_store.PostgresStore
	name := "slow-" + uuid.NewString()[:8]
	org := newPrincipalOrg(t, ctx, name)
	project := &models.Project{Name: name + "-app", RepoURL: "github.com/" + name + "/app", OrgID: org.OrgID}
	require.NoError(t, ps.CreateProject(ctx, project))
	projectID, pr := project.ProjectID, 7
	job, err := (&DataUtils{db: testDB}).CreateJob(DataSetup{"Status": "failed", "OrgID": org.OrgID, "ProjectID": &projectID})
	require.NoError(t, err)
	event := &models.CIEvent{OrgID: org.OrgID, ProjectID: &projectID, Source: models.CIEventSourceWebhook, Provider: "github",
		EventType: "pull_request", Repo: name + "/app", CommitSHA: "head1", PRNumber: &pr, Status: models.CIEventStatusEvaluated,
		EvalJobID: &job.JobID}
	require.NoError(t, testDB.Create(event).Error)
	workflow := &models.WorkflowInstance{OrgID: org.OrgID, ProjectID: &projectID, Name: "test", WorkflowSecurityID: "test",
		Status: "failed", EventID: &event.EventID}
	require.NoError(t, testDB.Create(workflow).Error)
	node := &models.WorkflowNode{WorkflowID: workflow.WorkflowID, Name: "unit", DisplayName: "unit", Status: "failed",
		Condition: "all_success", JobID: &job.JobID, JobSpec: models.JSONB{}}
	require.NoError(t, testDB.Create(node).Error)
	require.NoError(t, testDB.Model(&models.Job{}).Where("job_id = ?", job.JobID).
		Updates(map[string]any{"workflow_id": workflow.WorkflowID, "workflow_node_id": node.NodeID}).Error)
	t.Cleanup(func() {
		for _, statement := range []string{
			"UPDATE ci_events SET eval_job_id = NULL WHERE org_id = ?",
			"UPDATE workflow_nodes SET job_id = NULL WHERE workflow_id IN (SELECT workflow_id FROM workflow_instances WHERE org_id = ?)",
			"DELETE FROM jobs WHERE org_id = ?",
			"DELETE FROM workflow_instances WHERE org_id = ?",
			"DELETE FROM ci_events WHERE org_id = ?",
			"DELETE FROM projects WHERE org_id = ?",
		} {
			assert.NoError(t, testDB.Exec(statement, org.OrgID).Error, statement)
		}
	})
	return project, workflow.WorkflowID
}

func countJobs(t *testing.T, workflowID string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, testDB.Model(&models.Job{}).Where("workflow_id = ?", workflowID).Count(&n).Error)
	return n
}

// A retry while the provider is slow gives a command ID, not a timeout. The
// same command joins the run, the result can be read later, and the job is
// retried one time only.
func TestPRCommand_SlowProviderGivesIDAndRetriesOnce(t *testing.T) {
	project, workflowID := committedRetryFixture(t)
	client := &slowVCSClient{commandVCSClient: &commandVCSClient{subjects: map[string][]string{"alice": {"repository_write"}}},
		release: make(chan struct{})}
	h := handlers.NewWebhookHandler(postgres_store.PostgresStore, corndogs.NewMockClient())
	h.AddVCSClient(vcs.GitHub, client)
	request := approvals.Request{Project: project, PRNumber: 7, Channel: models.CIApprovalChannelUI, Provider: "github",
		Login: "alice", Command: approvals.Command{Name: approvals.CommandRetry}}

	// The request ends before the command does.
	requestCtx, endRequest := context.WithCancel(context.Background())
	first, err := h.StartCommand(requestCtx, request, 50*time.Millisecond)
	require.NoError(t, err)
	endRequest()
	require.Equal(t, models.PRCommandRunRunning, first.State)
	require.NotEmpty(t, first.ID)

	second, err := h.StartCommand(context.Background(), request, 50*time.Millisecond)
	require.NoError(t, err)
	assert.Equal(t, first.ID, second.ID, "an identical command joins the running one")
	other := request
	other.Login = "mallory"
	refusedRun, err := h.StartCommand(context.Background(), other, 50*time.Millisecond)
	require.NoError(t, err)
	assert.NotEqual(t, first.ID, refusedRun.ID, "another person is another command")

	close(client.release)
	var run approvals.CommandRun
	require.Eventually(t, func() bool {
		run, err = h.CommandRun(context.Background(), project, first.ID)
		return err == nil && run.State != models.PRCommandRunRunning
	}, 20*time.Second, 50*time.Millisecond)
	require.Equal(t, models.PRCommandRunDone, run.State, "%v", run.Err)
	assert.Equal(t, "retried 1 jobs", run.Result.Message)
	require.Len(t, run.Result.RetriedJobs, 1)

	var audits int64
	require.NoError(t, testDB.Raw(`SELECT count(*) FROM audit_events WHERE action = 'ci_command.retry' AND subject_id = ? AND details::text LIKE ?`,
		project.ProjectID, "%"+run.Result.RetriedJobs[0]+"%").Scan(&audits).Error)
	assert.EqualValues(t, 1, audits, "the audit names the new job")

	// The operator sends it again: the job is already active.
	again, err := h.StartCommand(context.Background(), request, 10*time.Second)
	require.NoError(t, err)
	require.Equal(t, models.PRCommandRunDone, again.State, "%v", again.Err)
	assert.Equal(t, "retried 0 jobs", again.Result.Message)
	assert.EqualValues(t, 2, countJobs(t, workflowID), "the failed job and one retry")

	// A refusal keeps its meaning when it is read back.
	require.Eventually(t, func() bool {
		run, err = h.CommandRun(context.Background(), project, refusedRun.ID)
		return err == nil && run.State == models.PRCommandRunFailed
	}, 20*time.Second, 50*time.Millisecond)
	assert.ErrorIs(t, run.Err, approvals.ErrNotAllowed)

	// A run belongs to its project.
	_, err = h.CommandRun(context.Background(), &models.Project{ProjectID: uuid.NewString()}, first.ID)
	assert.ErrorIs(t, err, store.ErrNotFound)
}

// Retries of one workflow from two people at the same time make one new job.
func TestRetryUnsuccessful_ConcurrentRetriesMakeOneJob(t *testing.T) {
	_, workflowID := committedRetryFixture(t)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := jobcontrol.RetryUnsuccessfulJobs(context.Background(), postgres_store.PostgresStore, corndogs.NewMockClient(), workflowID)
			if err != nil {
				assert.ErrorIs(t, err, jobcontrol.ErrWorkflowNotRetryable)
			}
		}()
	}
	close(start)
	wg.Wait()
	assert.EqualValues(t, 2, countJobs(t, workflowID))
}

// A webhook runs in a transaction and the API does not. The two lock kinds
// exclude each other, and each lock ends with its owner.
func TestWorkflowRetryLock(t *testing.T) {
	initTestDB()
	require.NoError(t, initErr)
	ps := postgres_store.PostgresStore
	id := uuid.NewString()
	none := func(context.Context) error { return nil }

	tx := testDB.Begin()
	require.NoError(t, tx.Error)
	txCtx := context.WithValue(context.Background(), postgres_store.GetTxContextKey(), tx)
	acquired, err := ps.WithWorkflowRetryLock(txCtx, id, none)
	require.NoError(t, err)
	require.True(t, acquired)
	acquired, err = ps.WithWorkflowRetryLock(context.Background(), id, none)
	require.NoError(t, err)
	assert.False(t, acquired, "the transaction holds the lock until it ends")
	require.NoError(t, tx.Commit().Error)

	wanted := errors.New("from fn")
	acquired, err = ps.WithWorkflowRetryLock(context.Background(), id, func(context.Context) error {
		inner, innerErr := ps.WithWorkflowRetryLock(context.Background(), id, none)
		assert.NoError(t, innerErr)
		assert.False(t, inner)
		return wanted
	})
	assert.True(t, acquired)
	assert.ErrorIs(t, err, wanted)
	acquired, err = ps.WithWorkflowRetryLock(context.Background(), id, none)
	require.NoError(t, err)
	assert.True(t, acquired, "the lock is released after an error")
}

func TestPRCommandRunStore(t *testing.T) {
	RunTransactionalTest(t, func(ctx context.Context, tx *gorm.DB) {
		ps := postgres_store.PostgresStore
		org, project, _ := requiredSetProject(t, ctx, tx, "command-runs")
		newRun := func(key, source string) *models.PRCommandRun {
			run := &models.PRCommandRun{OrgID: org.OrgID, ProjectID: project.ProjectID, PRNumber: 1, Command: "retry", Channel: "ui", DedupeKey: key}
			if source != "" {
				run.SourceObject = &source
			}
			return run
		}

		// A run with no heartbeat is interrupted, and does not block.
		first, started, err := ps.BeginPRCommandRun(ctx, newRun("key", ""), time.Minute)
		require.NoError(t, err)
		require.True(t, started)
		require.NoError(t, tx.Exec("UPDATE pr_command_runs SET heartbeat_at = now() - interval '5 minutes' WHERE run_id = ?", first.RunID).Error)
		read, err := ps.GetPRCommandRun(ctx, project.ProjectID, first.RunID, time.Minute)
		require.NoError(t, err)
		assert.Equal(t, models.PRCommandRunInterrupted, read.State)
		next, started, err := ps.BeginPRCommandRun(ctx, newRun("key", ""), time.Minute)
		require.NoError(t, err)
		assert.True(t, started)
		assert.NotEqual(t, first.RunID, next.RunID)

		// A redelivery of a finished source object is not a new run; one of a
		// failed run is.
		done, started, err := ps.BeginPRCommandRun(ctx, newRun("source:1", "github:comment:1"), time.Minute)
		require.NoError(t, err)
		require.True(t, started)
		done.State, done.Result = models.PRCommandRunDone, []byte(`{"message":"retried 1 jobs"}`)
		require.NoError(t, ps.FinishPRCommandRun(ctx, done))
		current, started, err := ps.BeginPRCommandRun(ctx, newRun("source:1", "github:comment:1"), time.Minute)
		require.NoError(t, err)
		assert.False(t, started)
		assert.Equal(t, done.RunID, current.RunID)
		done.State = models.PRCommandRunFailed
		require.NoError(t, ps.FinishPRCommandRun(ctx, done))
		_, started, err = ps.BeginPRCommandRun(ctx, newRun("source:1", "github:comment:1"), time.Minute)
		require.NoError(t, err)
		assert.True(t, started)

		// Old runs are removed.
		require.NoError(t, tx.Exec("UPDATE pr_command_runs SET created_at = now() - interval '40 days' WHERE run_id = ?", first.RunID).Error)
		_, _, err = ps.BeginPRCommandRun(ctx, newRun("other", ""), time.Minute)
		require.NoError(t, err)
		_, err = ps.GetPRCommandRun(ctx, project.ProjectID, first.RunID, time.Minute)
		assert.ErrorIs(t, err, store.ErrNotFound)
	})
}

// The scratch directories of a job are stored, and a retry keeps them.
func TestJobMemoryScratch_StoredAndKeptByRetry(t *testing.T) {
	RunTransactionalTest(t, func(ctx context.Context, tx *gorm.DB) {
		ps := postgres_store.PostgresStore
		plain, err := (&DataUtils{db: tx}).CreateJob(DataSetup{"Status": "failed"})
		require.NoError(t, err)
		stored, err := ps.GetJobByID(ctx, plain.JobID)
		require.NoError(t, err)
		assert.Empty(t, stored.ResourceMemoryScratch)

		require.NoError(t, tx.Exec(`UPDATE jobs SET resource_memory_limit = '24Gi', resource_memory_scratch = '[{"path":"/scratch/target","size":"12Gi"}]' WHERE job_id = ?`, plain.JobID).Error)
		stored, err = ps.GetJobByID(ctx, plain.JobID)
		require.NoError(t, err)
		retried, err := jobcontrol.RetryJob(ctx, ps, nil, stored)
		require.NoError(t, err)
		again, err := ps.GetJobByID(ctx, retried.JobID)
		require.NoError(t, err)
		require.Len(t, again.ResourceMemoryScratch, 1)
		assert.Equal(t, "/scratch/target", again.ResourceMemoryScratch[0].Path)
		assert.Equal(t, "12Gi", again.ResourceMemoryScratch[0].Size)

		_, err = jobcontrol.RetryJobWithShifts(ctx, ps, nil, stored, models.RunShifts{MemoryLimit: "8Gi"})
		assert.ErrorContains(t, err, "memory_scratch", "a memory limit below the scratch size is refused")
	})
}

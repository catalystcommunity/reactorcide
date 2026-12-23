package test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/checkauth"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/config"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/corndogs"
	pb "github.com/catalystcommunity/reactorcide/coordinator_api/internal/corndogs/v1alpha1"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/handlers"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/tokencaps"
)

// A submission whose response is lost is sent again with the same operation
// ID. Each workflow and each job must exist once, whatever part of the first
// submission the coordinator accepted.
func TestTriggerSubmission_RepeatAfterLostResponse(t *testing.T) {
	owner := createTestUser(t)
	project := createTestProject(t, owner.UserID, "https://example.invalid/"+uniqueName("repo"), false)
	db, err := gorm.Open(postgres.Open(config.DbUri), &gorm.Config{})
	require.NoError(t, err)
	type counts struct{ workflows, jobs int64 }

	setup := func(t *testing.T) (func(context.Context) *httptest.ResponseRecorder, func() counts, *corndogs.MockClient, *models.Job) {
		t.Helper()
		parent := &models.Job{UserID: owner.UserID, OrgID: project.OrgID, ProjectID: &project.ProjectID, Name: "eval",
			Status: "running", QueueName: "reactorcide-jobs", RunnerImage: "alpine:latest", JobCommand: "true", TimeoutSeconds: 60}
		require.NoError(t, store.AppStore.CreateJob(context.Background(), parent))
		mock := corndogs.NewMockClient()
		handler := handlers.NewJobHandler(store.AppStore, mock)
		batch := func(id string) map[string]any {
			return map[string]any{"id": id, "name": id,
				"jobs": []map[string]any{{"job_name": id + "-job", "job_command": "make", "container_image": "alpine:latest"}}}
		}
		body, err := json.Marshal(map[string]any{"type": "trigger_job", "operation_id": "op-1", "workflows": []any{batch("first"), batch("second")}})
		require.NoError(t, err)
		caps, err := tokencaps.New(tokencaps.JobsSubmit)
		require.NoError(t, err)
		submit := func(ctx context.Context) *httptest.ResponseRecorder {
			ctx = checkauth.SetPrincipalContext(ctx, &checkauth.Principal{CredentialType: "job_token",
				BoundJobID: parent.JobID, OrganizationIDs: []string{parent.OrgID}, Capabilities: caps})
			ctx = context.WithValue(ctx, handlers.GetContextKey("job_id"), parent.JobID)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/"+parent.JobID+"/triggers", bytes.NewReader(body))
			rr := httptest.NewRecorder()
			handler.SubmitTriggers(rr, req.WithContext(ctx))
			return rr
		}
		count := func() counts {
			var c counts
			require.NoError(t, db.Model(&models.WorkflowInstance{}).Where("parent_job_id = ?", parent.JobID).Count(&c.workflows).Error)
			require.NoError(t, db.Model(&models.Job{}).Where("workflow_id IN (SELECT workflow_id FROM workflow_instances WHERE parent_job_id = ?)", parent.JobID).Count(&c.jobs).Error)
			return c
		}
		return submit, count, mock, parent
	}

	t.Run("the connection closes while the coordinator works", func(t *testing.T) {
		submit, count, mock, _ := setup(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		mock.SubmitTaskToQueueFunc = func(ctx context.Context, queue string, _ *corndogs.TaskPayload, _ int64) (*pb.Task, error) {
			cancel() // the client goes away during the first workflow
			return &pb.Task{Uuid: uuid.NewString(), Queue: queue}, ctx.Err()
		}
		submit(ctx)
		require.Equal(t, counts{2, 2}, count())
		require.Equal(t, http.StatusCreated, submit(context.Background()).Code)
		require.Equal(t, counts{2, 2}, count(), "the repeat starts nothing again")
	})

	t.Run("the second workflow fails", func(t *testing.T) {
		submit, count, mock, _ := setup(t)
		calls := 0
		mock.SubmitTaskToQueueFunc = func(_ context.Context, queue string, _ *corndogs.TaskPayload, _ int64) (*pb.Task, error) {
			if calls++; calls == 2 {
				return nil, errors.New("queue is unavailable")
			}
			return &pb.Task{Uuid: uuid.NewString(), Queue: queue}, nil
		}
		first := submit(context.Background())
		require.Contains(t, first.Body.String(), `"disposition":"submission_failed"`)
		second := submit(context.Background())
		require.Equal(t, http.StatusCreated, second.Code, second.Body.String())
		require.Contains(t, second.Body.String(), `"status":"failed"`, "the repeat does not hide the failed workflow")
		require.Equal(t, 2, calls, "the repeat submits no job again")
		require.Equal(t, counts{2, 2}, count())
	})

	t.Run("another submission of the job still runs", func(t *testing.T) {
		submit, count, _, parent := setup(t)
		locker := store.AppStore.(store.TriggerSubmissionLocker)
		acquired, err := locker.WithTriggerSubmissionLock(context.Background(), parent.JobID, func(context.Context) error {
			rr := submit(context.Background())
			require.Equal(t, http.StatusConflict, rr.Code, rr.Body.String())
			require.Contains(t, rr.Body.String(), "submission_in_progress")
			return nil
		})
		require.NoError(t, err)
		require.True(t, acquired)
		require.Equal(t, counts{0, 0}, count())
		require.Equal(t, http.StatusCreated, submit(context.Background()).Code)
		require.Equal(t, counts{2, 2}, count())
	})
}

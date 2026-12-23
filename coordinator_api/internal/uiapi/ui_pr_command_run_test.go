package uiapi

import (
	"context"
	"testing"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/approvals"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/uiapi/csilapi"
)

// fakeRunnerExecutor is an approval path that can take longer than a request.
type fakeRunnerExecutor struct {
	fakeExecutor
	run     approvals.CommandRun
	pending bool
	wait    time.Duration
}

func (f *fakeRunnerExecutor) StartCommand(_ context.Context, _ approvals.Request, wait time.Duration) (approvals.CommandRun, error) {
	f.wait = wait
	return f.run, nil
}

func (f *fakeRunnerExecutor) CommandRun(_ context.Context, _ *models.Project, id string) (approvals.CommandRun, error) {
	if id != f.run.ID {
		return approvals.CommandRun{}, store.ErrNotFound
	}
	return f.run, nil
}

func (f *fakeRunnerExecutor) HeadReviewsWithin(context.Context, *models.Project, int, time.Duration) (*approvals.HeadReviews, bool, error) {
	return &approvals.HeadReviews{HeadSHA: "head"}, f.pending, nil
}

func TestPrCommandRuns(t *testing.T) {
	svc, st, deps, project := seedTrustFixture(t)
	executor := &fakeRunnerExecutor{run: approvals.CommandRun{ID: "run-1", State: models.PRCommandRunRunning}, pending: true}
	deps.Approvals = executor
	user := st.putUser(models.User{UserID: "user-1"})
	seedProjectMember(st, user.UserID, project.ProjectID)
	ctx := mintSessionCtx(t, deps, user.UserID)
	command := csilapi.PrCommandRequest{ProjectId: project.ProjectID, PrNumber: 4, Command: "retry"}
	read := csilapi.GetPrCommandRequest{ProjectId: project.ProjectID, CommandId: "run-1"}

	resp, err := svc.PrCommand(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Pending == nil || !*resp.Pending || resp.CommandId == nil || *resp.CommandId != "run-1" {
		t.Fatalf("pending response: %+v", resp)
	}
	if executor.wait <= 0 || executor.wait >= 15*time.Second {
		t.Fatalf("the request waits %s; the gateway stops it after 15s", executor.wait)
	}
	got, err := svc.GetPrCommand(ctx, read)
	if err != nil || got.State != "running" {
		t.Fatalf("running: %+v, %v", got, err)
	}

	executor.run.State, executor.run.Result = models.PRCommandRunDone, approvals.Result{Effect: "retry", Message: "retried 1 jobs", RetriedJobs: []string{"job-2"}}
	if got, err = svc.GetPrCommand(ctx, read); err != nil || got.Message != "retried 1 jobs" || len(got.RetriedJobs) != 1 {
		t.Fatalf("done: %+v, %v", got, err)
	}

	executor.run = approvals.CommandRun{ID: "run-1", State: models.PRCommandRunFailed, Err: &approvals.StoredError{Code: approvals.CodeNotAllowed, Message: "no subject"}}
	if got, err = svc.GetPrCommand(ctx, read); err != nil || got.ErrorCode == nil || *got.ErrorCode != "forbidden" || got.Message != "no subject" {
		t.Fatalf("failed: %+v, %v", got, err)
	}
	_, err = svc.PrCommand(ctx, command)
	requireCode(t, err, "forbidden")

	_, err = svc.GetPrCommand(ctx, csilapi.GetPrCommandRequest{ProjectId: project.ProjectID, CommandId: "other"})
	requireCode(t, err, "not_found")
	if _, err = svc.GetPrCommand(anonCtx(), read); err == nil {
		t.Fatal("an anonymous caller read a command")
	}

	// An older client must not read a pending state as "no review needed".
	reviews, err := svc.GetPrApprovals(ctx, csilapi.GetPrApprovalsRequest{ProjectId: project.ProjectID, PrNumber: 4})
	if err != nil {
		t.Fatal(err)
	}
	if reviews.Pending == nil || !*reviews.Pending || reviews.ReviewsState == nil || *reviews.ReviewsState != "pending" || reviews.HeadSha != "head" {
		t.Fatalf("pending reviews: %+v", reviews)
	}
}

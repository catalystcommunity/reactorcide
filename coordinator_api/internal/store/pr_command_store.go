package store

import (
	"context"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
)

// PRCommandRunStore records the runs of pull request commands.
type PRCommandRunStore interface {
	// BeginPRCommandRun stores a new running run and returns started true.
	// When the same command is already running (DedupeKey), or a run of the
	// same SourceObject is running or done, it stores nothing and returns
	// that run. A run with no heartbeat for staleAfter counts as
	// interrupted, not as running.
	BeginPRCommandRun(ctx context.Context, run *models.PRCommandRun, staleAfter time.Duration) (current *models.PRCommandRun, started bool, err error)
	// TouchPRCommandRun records that the run is still active.
	TouchPRCommandRun(ctx context.Context, runID string) error
	// FinishPRCommandRun stores the end state of a run.
	FinishPRCommandRun(ctx context.Context, run *models.PRCommandRun) error
	// GetPRCommandRun returns a run of the project, or ErrNotFound. A run
	// with no heartbeat for staleAfter is returned as interrupted.
	GetPRCommandRun(ctx context.Context, projectID, runID string, staleAfter time.Duration) (*models.PRCommandRun, error)
}

// WorkflowRetryLocker serializes the retries of one workflow across replicas.
type WorkflowRetryLocker interface {
	// WithWorkflowRetryLock runs fn while it holds the retry lock of the
	// workflow. It does not wait: acquired is false, and fn does not run,
	// when another retry holds the lock. In a transaction the lock lasts
	// until the transaction ends.
	WithWorkflowRetryLock(ctx context.Context, workflowID string, fn func(ctx context.Context) error) (acquired bool, err error)
}

// TriggerSubmissionLocker serializes the trigger submissions of one parent
// job across replicas. A client that lost the response sends the same
// submission again, possibly while the first one still runs.
type TriggerSubmissionLocker interface {
	// WithTriggerSubmissionLock runs fn while it holds the submission lock of
	// the parent job. It does not wait: acquired is false, and fn does not
	// run, when another submission holds the lock.
	WithTriggerSubmissionLock(ctx context.Context, parentJobID string, fn func(ctx context.Context) error) (acquired bool, err error)
}

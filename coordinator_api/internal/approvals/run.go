package approvals

import (
	"context"
	"errors"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
)

// CommandRun is one run of a command. State is a models.PRCommandRun* value.
// Result is set when the run is done, and Err when it failed. A coordinator
// store that cannot record runs gives a run with no ID, which is never
// running.
type CommandRun struct {
	ID     string
	State  string
	Result Result
	Err    error
}

// Runner runs commands that can take longer than an HTTP request.
type Runner interface {
	// StartCommand starts the command and waits for it, but not longer than
	// wait. The work does not stop when ctx ends. An identical command of the
	// same person that is running is joined, not started again.
	StartCommand(ctx context.Context, request Request, wait time.Duration) (CommandRun, error)
	// CommandRun returns a run of the project, or store.ErrNotFound.
	CommandRun(ctx context.Context, project *models.Project, runID string) (CommandRun, error)
	// HeadReviewsWithin is Executor.HeadReviews with a limit. When the state
	// is not known within wait, it returns pending true and what is known
	// (possibly the head), and the work continues for the next call.
	HeadReviewsWithin(ctx context.Context, project *models.Project, prNumber int, wait time.Duration) (reviews *HeadReviews, pending bool, err error)
}

// InlineWait is how long an API request waits for a command or for the review
// state. It must be shorter than the timeout of the HTTP gateway (15 seconds
// for Contour).
const InlineWait = 8 * time.Second

// InterruptedMessage explains a run whose coordinator stopped.
const InterruptedMessage = "the coordinator stopped before the command ended; look at the jobs of the pull request, then send the command again if necessary"

// PendingMessage tells the operator how to get the result of a running run.
func PendingMessage(runID string) string {
	return "the command is still running; its command ID is " + runID
}

// Error codes of a failed run.
const (
	CodeNotAllowed  = "forbidden"
	CodeHeadChanged = "conflict"
	CodeClosed      = "failed_precondition"
	CodeInvalid     = "invalid_argument"
)

// ErrorCode is the stored code of a command error.
func ErrorCode(err error) string {
	switch {
	case errors.Is(err, ErrNotAllowed):
		return CodeNotAllowed
	case errors.Is(err, ErrHeadChanged):
		return CodeHeadChanged
	case errors.Is(err, ErrPullRequestClosed):
		return CodeClosed
	}
	return CodeInvalid
}

// StoredError is the error of a failed run, read back from the store. It
// unwraps to the sentinel of its code, so errors.Is works as for the original.
type StoredError struct{ Code, Message string }

func (e *StoredError) Error() string { return e.Message }

func (e *StoredError) Unwrap() error {
	switch e.Code {
	case CodeNotAllowed:
		return ErrNotAllowed
	case CodeHeadChanged:
		return ErrHeadChanged
	case CodeClosed:
		return ErrPullRequestClosed
	}
	return nil
}

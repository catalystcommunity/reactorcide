package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/approvals"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/runshifts"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/vcs"
	"github.com/sirupsen/logrus"
)

// A pull request command can be slow: it calls the VCS provider and Corndogs,
// and both are slow while CI is busy. The HTTP gateway stops a request after
// about 15 seconds, and a provider stops a webhook delivery. Thus the work
// does not depend on the request: it has its own time limit, and a run row
// gives the operator its result (docs/organizations-and-ci-policy.md "Result
// of a slow command").

var _ approvals.Runner = (*WebhookHandler)(nil)

const (
	// commandRunTimeout limits one run.
	commandRunTimeout = 15 * time.Minute
	// commandHeartbeatInterval and commandStaleAfter find a run whose
	// coordinator stopped.
	commandHeartbeatInterval = 10 * time.Second
	commandStaleAfter        = time.Minute
	// commandPollInterval is how often a joined run is read.
	commandPollInterval = 500 * time.Millisecond
	// commandStoreTimeout limits the write of the run result.
	commandStoreTimeout = 30 * time.Second
	// commandReplyTimeout limits the reply comment to a command comment.
	commandReplyTimeout = time.Minute
)

// commandDedupeKey names the same command of the same person.
func commandDedupeKey(request approvals.Request) string {
	person := "vcs:" + request.Provider + "/" + strings.ToLower(request.Login)
	switch {
	case request.UserID != "":
		person = "user:" + request.UserID
	case request.PrincipalID != "":
		person = "principal:" + request.PrincipalID
	case request.TokenID != "":
		person = "token:" + request.TokenID
	}
	key, _ := json.Marshal([]any{request.Project.ProjectID, request.PRNumber, request.Command.Name, request.Command.Label,
		request.Command.Workflow, runshifts.Describe(request.Command.Shifts), request.HeadSHA, person})
	return string(key)
}

func newCommandRun(request approvals.Request) *models.PRCommandRun {
	return &models.PRCommandRun{OrgID: request.Project.OwnershipOrgID(), ProjectID: request.Project.ProjectID,
		PRNumber: request.PRNumber, Command: request.Command.Name, Channel: request.Channel,
		DedupeKey: commandDedupeKey(request)}
}

// StartCommand implements approvals.Runner.
func (h *WebhookHandler) StartCommand(ctx context.Context, request approvals.Request, wait time.Duration) (approvals.CommandRun, error) {
	runs, ok := h.store.(store.PRCommandRunStore)
	if !ok || request.Project == nil {
		return finishedRun("", h.executeSafely(ctx, request)), nil
	}
	row, started, err := runs.BeginPRCommandRun(ctx, newCommandRun(request), commandStaleAfter)
	if err != nil {
		return approvals.CommandRun{}, fmt.Errorf("could not start the command: %w", err)
	}
	if !started {
		h.logger.WithFields(logrus.Fields{"run_id": row.RunID, "pr_number": request.PRNumber, "command": request.Command.Name}).
			Info("The same pull request command is already running; joining it")
		return h.awaitCommandRun(ctx, runs, request.Project, row.RunID, wait)
	}

	done := make(chan approvals.CommandRun, 1)
	runID := row.RunID
	go func() {
		workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commandRunTimeout)
		defer cancel()
		stop := h.keepRunAlive(workCtx, runs, runID)
		outcome := h.executeSafely(workCtx, request)
		stop()
		h.storeRunResult(ctx, runs, runID, outcome)
		done <- finishedRun(runID, outcome)
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case run := <-done:
		return run, nil
	case <-timer.C:
	case <-ctx.Done():
	}
	return approvals.CommandRun{ID: runID, State: models.PRCommandRunRunning}, nil
}

type commandOutcome struct {
	result approvals.Result
	err    error
}

// executeSafely runs the command. A panic outside of an HTTP handler would
// stop the coordinator, so it becomes an error of the command.
func (h *WebhookHandler) executeSafely(ctx context.Context, request approvals.Request) (outcome commandOutcome) {
	defer func() {
		if value := recover(); value != nil {
			h.logger.WithField("panic", value).WithField("command", request.Command.Name).Error("Pull request command panicked")
			outcome = commandOutcome{err: errors.New("the command stopped because of an internal error")}
		}
	}()
	result, err := h.Execute(ctx, request)
	return commandOutcome{result: result, err: err}
}

func finishedRun(runID string, outcome commandOutcome) approvals.CommandRun {
	if outcome.err != nil {
		return approvals.CommandRun{ID: runID, State: models.PRCommandRunFailed, Err: outcome.err}
	}
	return approvals.CommandRun{ID: runID, State: models.PRCommandRunDone, Result: outcome.result}
}

func (h *WebhookHandler) keepRunAlive(ctx context.Context, runs store.PRCommandRunStore, runID string) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(commandHeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := runs.TouchPRCommandRun(ctx, runID); err != nil && ctx.Err() == nil {
					h.logger.WithError(err).WithField("run_id", runID).Warn("Could not record the heartbeat of a pull request command")
				}
			}
		}
	}()
	return func() { cancel(); <-stopped }
}

func (h *WebhookHandler) storeRunResult(ctx context.Context, runs store.PRCommandRunStore, runID string, outcome commandOutcome) {
	row := &models.PRCommandRun{RunID: runID, State: models.PRCommandRunDone, Message: outcome.result.Message}
	if outcome.err != nil {
		row.State, row.ErrorCode, row.Message = models.PRCommandRunFailed, approvals.ErrorCode(outcome.err), outcome.err.Error()
	} else if data, err := json.Marshal(outcome.result); err == nil {
		row.Result = data
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commandStoreTimeout)
	defer cancel()
	if err := runs.FinishPRCommandRun(ctx, row); err != nil {
		h.logger.WithError(err).WithFields(logrus.Fields{"run_id": runID, "state": row.State, "result": row.Message}).
			Error("Could not store the result of a pull request command")
	}
}

// awaitCommandRun reads a run until it ends, but not longer than wait.
func (h *WebhookHandler) awaitCommandRun(ctx context.Context, runs store.PRCommandRunStore, project *models.Project, runID string, wait time.Duration) (approvals.CommandRun, error) {
	deadline := time.Now().Add(wait)
	for {
		row, err := runs.GetPRCommandRun(ctx, project.ProjectID, runID, commandStaleAfter)
		if err != nil {
			return approvals.CommandRun{}, err
		}
		if row.State != models.PRCommandRunRunning || time.Now().After(deadline) {
			return runFromRow(row)
		}
		select {
		case <-ctx.Done():
			return runFromRow(row)
		case <-time.After(commandPollInterval):
		}
	}
}

// CommandRun implements approvals.Runner.
func (h *WebhookHandler) CommandRun(ctx context.Context, project *models.Project, runID string) (approvals.CommandRun, error) {
	runs, ok := h.store.(store.PRCommandRunStore)
	if !ok {
		return approvals.CommandRun{}, store.ErrNotFound
	}
	row, err := runs.GetPRCommandRun(ctx, project.ProjectID, runID, commandStaleAfter)
	if err != nil {
		return approvals.CommandRun{}, err
	}
	return runFromRow(row)
}

func runFromRow(row *models.PRCommandRun) (approvals.CommandRun, error) {
	run := approvals.CommandRun{ID: row.RunID, State: row.State}
	switch row.State {
	case models.PRCommandRunFailed:
		run.Err = &approvals.StoredError{Code: row.ErrorCode, Message: row.Message}
	case models.PRCommandRunDone:
		if err := json.Unmarshal(row.Result, &run.Result); err != nil {
			return approvals.CommandRun{}, fmt.Errorf("reading the result of command %s: %w", row.RunID, err)
		}
	}
	return run, nil
}

// executeFromProvider runs a command of a webhook delivery. The provider can
// stop waiting before the command ends, so the work does not stop with the
// request. A retry, or a rerun with shifts, records no approval action, so
// its source object is recorded here: a redelivery must not run it twice.
func (h *WebhookHandler) executeFromProvider(ctx context.Context, request approvals.Request) (approvals.Result, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commandRunTimeout)
	defer cancel()
	runs, ok := h.store.(store.PRCommandRunStore)
	repeats := request.Command.Name == approvals.CommandRetry || request.Command.Name == approvals.CommandRerun
	if !ok || !repeats || request.SourceObject == "" || request.Project == nil {
		return h.Execute(ctx, request)
	}
	row := newCommandRun(request)
	// The key is the object, not the person and command: two comments are
	// two commands. The retry lock of the workflow keeps them apart.
	row.DedupeKey = "source:" + request.Project.ProjectID + ":" + request.SourceObject
	row.SourceObject = &request.SourceObject
	current, started, err := runs.BeginPRCommandRun(ctx, row, commandStaleAfter)
	if err != nil {
		return approvals.Result{}, err
	}
	if !started {
		h.logger.WithFields(logrus.Fields{"run_id": current.RunID, "pr_number": request.PRNumber, "command": request.Command.Name}).
			Info("Ignoring a redelivery of a pull request command")
		return approvals.Result{Message: "already recorded"}, nil
	}
	// No heartbeat: the row is in the transaction of the delivery. Until it
	// commits, a redelivery waits at the insert above.
	result, err := h.Execute(ctx, request)
	h.storeRunResult(ctx, runs, current.RunID, commandOutcome{result: result, err: err})
	return result, err
}

// reviewsFlightKeep is how long the result of a review evaluation waits for
// the next call, after the call that started it went away.
const reviewsFlightKeep = 30 * time.Second

// reviewsFlight is one evaluation of the required reviews of a pull request.
type reviewsFlight struct {
	done    chan struct{}
	reviews *approvals.HeadReviews
	err     error

	mu      sync.Mutex
	headSHA string
}

func (f *reviewsFlight) setHead(sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headSHA = sha
}

func (f *reviewsFlight) head() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.headSHA
}

type reviewsFlights struct {
	mu    sync.Mutex
	items map[string]*reviewsFlight
}

func reviewsFlightKey(project *models.Project, prNumber int) string {
	return fmt.Sprintf("%s#%d", project.ProjectID, prNumber)
}

// forget drops the evaluation of a pull request, so that a later call does not
// get a state from before a command.
func (r *reviewsFlights) forget(key string, flight *reviewsFlight) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if flight == nil || r.items[key] == flight {
		delete(r.items, key)
	}
}

// HeadReviewsWithin implements approvals.Runner. The evaluation of a large
// pull request reads every page of its diff. Calls that come while it runs
// share it, and the next call after it gets its result.
func (h *WebhookHandler) HeadReviewsWithin(ctx context.Context, project *models.Project, prNumber int, wait time.Duration) (*approvals.HeadReviews, bool, error) {
	key := reviewsFlightKey(project, prNumber)
	h.reviews.mu.Lock()
	flight := h.reviews.items[key]
	if flight == nil {
		flight = &reviewsFlight{done: make(chan struct{})}
		if h.reviews.items == nil {
			h.reviews.items = map[string]*reviewsFlight{}
		}
		h.reviews.items[key] = flight
		go h.flyReviews(context.WithoutCancel(ctx), project, prNumber, key, flight)
	}
	h.reviews.mu.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-flight.done:
		h.reviews.forget(key, flight)
		return flight.reviews, false, flight.err
	case <-timer.C:
	case <-ctx.Done():
	}
	return &approvals.HeadReviews{HeadSHA: flight.head()}, true, nil
}

func (h *WebhookHandler) flyReviews(ctx context.Context, project *models.Project, prNumber int, key string, flight *reviewsFlight) {
	ctx, cancel := context.WithTimeout(ctx, reviewsPublishTimeout)
	defer cancel()
	defer func() {
		if value := recover(); value != nil {
			h.logger.WithField("panic", value).WithField("pr_number", prNumber).Error("The required reviews evaluation panicked")
			flight.reviews, flight.err = nil, errors.New("the evaluation stopped because of an internal error")
		}
		close(flight.done)
		time.AfterFunc(reviewsFlightKeep, func() { h.reviews.forget(key, flight) })
	}()
	flight.reviews, flight.err = h.headReviews(ctx, project, prNumber, flight.setHead)
}

// changedPathsCache keeps the changed paths of recent pull request revisions.
// A base and a head commit always give the same diff, and one command can
// need it more than one time.
type changedPathsCache struct {
	mu    sync.Mutex
	paths map[string][]string
	order []string
}

const changedPathsCacheSize = 64

func (c *changedPathsCache) get(key string) ([]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	paths, ok := c.paths[key]
	return paths, ok
}

func (c *changedPathsCache) put(key string, paths []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.paths == nil {
		c.paths = map[string][]string{}
	}
	if _, ok := c.paths[key]; !ok {
		c.order = append(c.order, key)
	}
	c.paths[key] = paths
	for len(c.order) > changedPathsCacheSize {
		delete(c.paths, c.order[0])
		c.order = c.order[1:]
	}
}

// changedPaths lists the files that a pull request changes. Only VCSStar lists
// are kept: its client makes sure that the list is of exactly this base and
// head. GitHub and GitLab list the files of the pull request as it is now.
func (h *WebhookHandler) changedPaths(ctx context.Context, lister vcs.PRFileLister, target *prTarget) ([]string, error) {
	pr := target.PR
	key := ""
	if target.Provider == vcs.VCSStar && pr.BaseSHA != "" && pr.HeadSHA != "" {
		key = strings.Join([]string{target.CloneURL, target.Repo, pr.BaseSHA, pr.HeadSHA}, "\n")
		if paths, ok := h.changed.get(key); ok {
			return paths, nil
		}
	}
	start := time.Now()
	paths, err := lister.ListPRFiles(ctx, target.Repo, pr)
	if err != nil {
		return nil, err
	}
	h.logger.WithFields(logrus.Fields{"pr_number": pr.Number, "files": len(paths), "duration_ms": time.Since(start).Milliseconds()}).
		Debug("Listed the pull request files")
	if key != "" {
		h.changed.put(key, paths)
	}
	return paths, nil
}

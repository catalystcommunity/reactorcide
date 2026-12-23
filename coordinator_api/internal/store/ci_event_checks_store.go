package store

import (
	"context"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
)

// CIEventChecksStore holds what the "Reactorcide Checks" aggregate status of
// a CI event needs. It is separate from Store, like CIEventStore, so callers
// type-assert it and keep the pre-event behavior when it is absent.
type CIEventChecksStore interface {
	// WithCIEventChecksLock runs fn in a transaction that holds an advisory
	// lock on the event. Reads and writes through the ctx passed to fn use
	// that transaction, so a recompute and publish on one replica cannot
	// interleave with another replica's for the same event.
	WithCIEventChecksLock(ctx context.Context, eventID string, fn func(ctx context.Context) error) error
	// ListRootWorkflowInstancesForEvent returns the root workflows the event
	// created, oldest first.
	ListRootWorkflowInstancesForEvent(ctx context.Context, eventID string) ([]models.WorkflowInstance, error)
	// SaveCIEventChecks records the last published checks state.
	SaveCIEventChecks(ctx context.Context, eventID string, checks models.CIEventChecks) error
	// SetCIEventPolicyViolationCount records how many changed CI files the
	// coordinator policy refused for the event.
	SetCIEventPolicyViolationCount(ctx context.Context, eventID string, count int) error
}

// CIEventChecksRetryStore tracks unpublished checks independently of the last
// successful post. Update the record only under the event checks lock.
type CIEventChecksRetryStore interface {
	SaveChecksPublishFailure(ctx context.Context, eventID string, since time.Time, retries int, next *time.Time, reason string) error
	DueChecksPublishRetries(ctx context.Context, now time.Time, limit int) ([]string, error)
	CountUnpostedChecks(ctx context.Context) (int64, error)
}

// CIEventSupersedeStore finds the newest event of a commit. Only that event
// posts the commit's "Reactorcide Checks" status: an older event of the same
// commit (for example the event a re-evaluation replaced) must not post over
// it.
type CIEventSupersedeStore interface {
	NewestCIEventForCommit(ctx context.Context, eventID string) (string, error)
}

// CIEventCommitPeersStore finds the other current events of the commit of an
// event: of each other pull request group (a push has none) and of each
// other tag, the newest event that is not a duplicate. A push, a merged pull
// request, and two tags can build the same commit. They share the commit's
// one "Reactorcide Checks" status, so the status shows the worst of their
// results.
type CIEventCommitPeersStore interface {
	// ListCommitPeerCIEvents first takes a lock on the commit in the
	// transaction of ctx (WithCIEventChecksLock), so the publishes of the
	// events of one commit run one after the other. Call it after the event
	// lock, never before.
	ListCommitPeerCIEvents(ctx context.Context, eventID string) ([]models.CIEvent, error)
}

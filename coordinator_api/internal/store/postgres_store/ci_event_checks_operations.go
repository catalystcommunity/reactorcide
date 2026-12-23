package postgres_store

import (
	"context"
	"fmt"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/ctxkey"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"gorm.io/gorm"
)

var _ store.CIEventChecksStore = PostgresDbStore{}
var _ store.CIEventCommitPeersStore = PostgresDbStore{}

// WithCIEventChecksLock serializes the checks recompute of one event across
// replicas. The lock is released when the transaction ends.
func (ps PostgresDbStore) WithCIEventChecksLock(ctx context.Context, eventID string, fn func(ctx context.Context) error) error {
	if !isValidUUID(eventID) {
		return store.ErrNotFound
	}
	return ps.getDB(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?)::bigint)", "ci_event_checks:"+eventID).Error; err != nil {
			return fmt.Errorf("acquiring event checks lock: %w", err)
		}
		return fn(context.WithValue(ctx, ctxkey.TxKey(), tx))
	})
}

func (ps PostgresDbStore) ListRootWorkflowInstancesForEvent(ctx context.Context, eventID string) ([]models.WorkflowInstance, error) {
	if !isValidUUID(eventID) {
		return nil, nil
	}
	// The root workflows the event created, and the workflows of earlier
	// events that it carries (a re-evaluation that did not change their
	// decision). A retry or a re-run of a workflow supersedes it: of each
	// chain (the first instance and its re-runs, rerun_of_workflow_id),
	// only the newest instance counts. Thus a re-run updates the checks,
	// and a second re-run starts from the newest instances.
	var workflows []models.WorkflowInstance
	if err := ps.getDB(ctx).Raw(`
WITH carried AS (
    SELECT coalesce(w.rerun_of_workflow_id, w.workflow_id) AS chain_id
      FROM ci_event_workflow_decisions d
      JOIN workflow_instances w ON w.workflow_id = d.workflow_id
     WHERE d.event_id = ? AND d.decision = ? AND d.workflow_id IS NOT NULL
), candidates AS (
    SELECT wi.*, coalesce(wi.rerun_of_workflow_id, wi.workflow_id) AS chain_id
      FROM workflow_instances wi
     WHERE wi.parent_workflow_id IS NULL
       AND (wi.event_id = ? OR wi.rerun_event_id = ? OR coalesce(wi.rerun_of_workflow_id, wi.workflow_id) IN (SELECT chain_id FROM carried))
), newest AS (
    SELECT DISTINCT ON (chain_id) * FROM candidates ORDER BY chain_id, created_at DESC, workflow_id DESC
)
SELECT * FROM newest ORDER BY created_at ASC, workflow_id ASC`,
		eventID, models.WorkflowDecisionCarried, eventID, eventID).Scan(&workflows).Error; err != nil {
		return nil, fmt.Errorf("failed to list event workflows: %w", err)
	}
	return workflows, nil
}

func (ps PostgresDbStore) SaveCIEventChecks(ctx context.Context, eventID string, checks models.CIEventChecks) error {
	return ps.updateCIEvent(ctx, eventID, map[string]interface{}{
		"checks_pending_since": nil,
		"checks_next_retry_at": nil,
		"checks_retries":       0,
		"checks_publish_error": "",
		"checks_state":         checks.State,
		"checks_description":   checks.Description,
		"checks_target_url":    checks.TargetURL,
		"checks_published_at":  time.Now().UTC(),
	})
}

func (ps PostgresDbStore) SaveChecksPublishFailure(ctx context.Context, eventID string, since time.Time, retries int, next *time.Time, reason string) error {
	return ps.updateCIEvent(ctx, eventID, map[string]interface{}{
		"checks_pending_since": since,
		"checks_next_retry_at": next,
		"checks_retries":       retries,
		"checks_publish_error": reason,
	})
}

func (ps PostgresDbStore) DueChecksPublishRetries(ctx context.Context, now time.Time, limit int) ([]string, error) {
	var ids []string
	err := ps.getDB(ctx).Model(&models.CIEvent{}).
		Where("checks_pending_since IS NOT NULL AND checks_next_retry_at <= ?", now).
		Order("checks_next_retry_at, event_id").Limit(limit).Pluck("event_id", &ids).Error
	return ids, err
}

func (ps PostgresDbStore) CountUnpostedChecks(ctx context.Context) (int64, error) {
	var count int64
	err := ps.getDB(ctx).Model(&models.CIEvent{}).Where("checks_pending_since IS NOT NULL").Count(&count).Error
	return count, err
}

func (ps PostgresDbStore) SetCIEventPolicyViolationCount(ctx context.Context, eventID string, count int) error {
	return ps.updateCIEvent(ctx, eventID, map[string]interface{}{"policy_violation_count": count})
}

// Apply the current project setting before choosing the newest event in each
// group. Older, excluded pushes remain available through the event audit API.
const checksPushRefScope = `(n.event_type <> 'push' OR coalesce(cardinality(p.push_refs), 0) = 0 OR n.ref = ANY(p.push_refs))`

// checksTagGroup is the tag of a tag event, else ”. Each tag of a commit
// has its own result: a release of one tag must not hide the release of
// another tag. The other events of a commit with no pull request are one
// group. %s is the table alias.
const checksTagGroup = `(CASE WHEN %[1]s.pr_number IS NULL AND %[1]s.ref LIKE 'refs/tags/%%' THEN %[1]s.ref ELSE '' END)`

var (
	checksTagGroupE = fmt.Sprintf(checksTagGroup, "e")
	checksTagGroupN = fmt.Sprintf(checksTagGroup, "n")
)

// NewestCIEventForCommit returns the newest event that is not a duplicate for
// the same project, commit, pull request, and tag as eventID. It returns eventID
// itself when it is current, or an empty ID if no event is in scope.
func (ps PostgresDbStore) NewestCIEventForCommit(ctx context.Context, eventID string) (string, error) {
	if !isValidUUID(eventID) {
		return eventID, nil
	}
	var row struct{ EventID string }
	err := ps.getDB(ctx).Raw(`SELECT n.event_id FROM ci_events e
		JOIN ci_events n ON n.project_id IS NOT DISTINCT FROM e.project_id AND n.commit_sha = e.commit_sha
		 AND n.pr_number IS NOT DISTINCT FROM e.pr_number AND `+checksTagGroupN+` = `+checksTagGroupE+` AND n.status <> ?
		LEFT JOIN projects p ON p.project_id = n.project_id
		WHERE e.event_id = ? AND e.commit_sha <> '' AND `+checksPushRefScope+`
		ORDER BY n.received_at DESC, n.event_id DESC LIMIT 1`, models.CIEventStatusDuplicate, eventID).Scan(&row).Error
	if err != nil {
		return "", fmt.Errorf("finding the newest event for the commit: %w", err)
	}
	return row.EventID, nil
}

// ListCommitPeerCIEvents returns, of each other pull request or tag group of the
// same project and commit as eventID, the newest event that is not a
// duplicate. It locks the commit first (see store.CIEventCommitPeersStore).
func (ps PostgresDbStore) ListCommitPeerCIEvents(ctx context.Context, eventID string) ([]models.CIEvent, error) {
	if !isValidUUID(eventID) {
		return nil, nil
	}
	db := ps.getDB(ctx)
	var key struct {
		ProjectID *string
		CommitSHA string
	}
	if err := db.Raw(`SELECT project_id, commit_sha FROM ci_events WHERE event_id = ?`, eventID).Scan(&key).Error; err != nil {
		return nil, fmt.Errorf("loading the event commit: %w", err)
	}
	if key.CommitSHA == "" {
		return nil, nil
	}
	project := ""
	if key.ProjectID != nil {
		project = *key.ProjectID
	}
	if err := db.Exec("SELECT pg_advisory_xact_lock(hashtext(?)::bigint)", "ci_commit_checks:"+project+":"+key.CommitSHA).Error; err != nil {
		return nil, fmt.Errorf("acquiring commit checks lock: %w", err)
	}
	var peers []models.CIEvent
	if err := db.Raw(`SELECT DISTINCT ON (n.pr_number, `+checksTagGroupN+`) n.* FROM ci_events e
		JOIN ci_events n ON n.project_id IS NOT DISTINCT FROM e.project_id AND n.commit_sha = e.commit_sha
		 AND (n.pr_number IS DISTINCT FROM e.pr_number OR `+checksTagGroupN+` <> `+checksTagGroupE+`) AND n.status <> ?
		LEFT JOIN projects p ON p.project_id = n.project_id
		WHERE e.event_id = ? AND e.commit_sha <> '' AND `+checksPushRefScope+`
		ORDER BY n.pr_number, `+checksTagGroupN+`, n.received_at DESC, n.event_id DESC`, models.CIEventStatusDuplicate, eventID).Scan(&peers).Error; err != nil {
		return nil, fmt.Errorf("listing the other events of the commit: %w", err)
	}
	return peers, nil
}

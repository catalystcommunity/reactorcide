package postgres_store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/ctxkey"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	_ store.PRCommandRunStore   = PostgresDbStore{}
	_ store.WorkflowRetryLocker = PostgresDbStore{}
)

// prCommandRunRetention is how long a finished run can be read.
const prCommandRunRetention = 30 * 24 * time.Hour

func (ps PostgresDbStore) BeginPRCommandRun(ctx context.Context, run *models.PRCommandRun, staleAfter time.Duration) (*models.PRCommandRun, bool, error) {
	if run == nil || !isValidUUID(run.ProjectID) || !isValidUUID(run.OrgID) || run.DedupeKey == "" {
		return nil, false, store.ErrInvalidInput
	}
	db := ps.getDB(ctx).WithContext(ctx)
	if err := db.Exec(`DELETE FROM pr_command_runs WHERE run_id IN (
		SELECT run_id FROM pr_command_runs WHERE created_at < now() - make_interval(secs => ?)
		ORDER BY created_at LIMIT 200 FOR UPDATE SKIP LOCKED)`, prCommandRunRetention.Seconds()).Error; err != nil {
		return nil, false, fmt.Errorf("removing old command runs: %w", err)
	}
	const sameCommand = "(dedupe_key = ? OR (project_id = ? AND source_object = ?))"
	if err := db.Exec(`UPDATE pr_command_runs SET state = 'interrupted', finished_at = now()
		WHERE state = 'running' AND heartbeat_at < clock_timestamp() - make_interval(secs => ?) AND `+sameCommand,
		staleAfter.Seconds(), run.DedupeKey, run.ProjectID, run.SourceObject).Error; err != nil {
		return nil, false, fmt.Errorf("closing interrupted command runs: %w", err)
	}
	// The run that blocks the insert can end before it is read. Then the
	// second attempt inserts.
	for attempt := 0; attempt < 3; attempt++ {
		run.State = models.PRCommandRunRunning
		result := db.Clauses(clause.OnConflict{DoNothing: true}, clause.Returning{}).Create(run)
		if result.Error != nil {
			return nil, false, fmt.Errorf("recording the command run: %w", result.Error)
		}
		if result.RowsAffected > 0 {
			return run, true, nil
		}
		var current models.PRCommandRun
		err := db.Where("((dedupe_key = ? AND state = 'running') OR (project_id = ? AND source_object = ? AND state IN ('running', 'done')))",
			run.DedupeKey, run.ProjectID, run.SourceObject).Order("created_at DESC").First(&current).Error
		if err == nil {
			return &current, false, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, false, fmt.Errorf("reading the command run: %w", err)
		}
	}
	return nil, false, fmt.Errorf("recording the command run: the same command started and ended at the same time")
}

func (ps PostgresDbStore) TouchPRCommandRun(ctx context.Context, runID string) error {
	return ps.getDB(ctx).WithContext(ctx).Exec(`UPDATE pr_command_runs SET heartbeat_at = clock_timestamp() WHERE run_id = ? AND state = 'running'`, runID).Error
}

func (ps PostgresDbStore) FinishPRCommandRun(ctx context.Context, run *models.PRCommandRun) error {
	if run == nil || !isValidUUID(run.RunID) {
		return store.ErrInvalidInput
	}
	var result any
	if len(run.Result) > 0 {
		result = string(run.Result)
	}
	// An interrupted run that ends after all still has a true result.
	update := ps.getDB(ctx).WithContext(ctx).Exec(`UPDATE pr_command_runs SET state = ?, error_code = ?, message = ?, result = ?::jsonb,
		finished_at = clock_timestamp(), heartbeat_at = clock_timestamp() WHERE run_id = ?`,
		run.State, run.ErrorCode, run.Message, result, run.RunID)
	if update.Error != nil {
		return update.Error
	}
	if update.RowsAffected == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (ps PostgresDbStore) GetPRCommandRun(ctx context.Context, projectID, runID string, staleAfter time.Duration) (*models.PRCommandRun, error) {
	if !isValidUUID(projectID) || !isValidUUID(runID) {
		return nil, store.ErrNotFound
	}
	var row struct {
		models.PRCommandRun
		Stale bool
	}
	result := ps.getDB(ctx).WithContext(ctx).Raw(`SELECT *, heartbeat_at < clock_timestamp() - make_interval(secs => ?) AS stale
		FROM pr_command_runs WHERE project_id = ? AND run_id = ?`, staleAfter.Seconds(), projectID, runID).Scan(&row)
	if result.Error != nil {
		return nil, result.Error
	}
	if result.RowsAffected == 0 {
		return nil, store.ErrNotFound
	}
	run := row.PRCommandRun
	if run.State == models.PRCommandRunRunning && row.Stale {
		run.State = models.PRCommandRunInterrupted
	}
	return &run, nil
}

// WithWorkflowRetryLock uses an advisory lock. In a transaction it is a
// transaction lock, so a second retry cannot start before the writes of the
// first are visible. Without one it is a session lock on its own connection:
// the retry submits jobs to Corndogs, and its job rows must be visible before
// that, so it must not run in a transaction. Both kinds use the same key.
func (ps PostgresDbStore) WithWorkflowRetryLock(ctx context.Context, workflowID string, fn func(ctx context.Context) error) (bool, error) {
	return ps.withTryAdvisoryLock(ctx, "workflow_retry:"+workflowID, fn)
}

// WithTriggerSubmissionLock serializes the trigger submissions of one parent
// job across replicas (see store.TriggerSubmissionLocker).
func (ps PostgresDbStore) WithTriggerSubmissionLock(ctx context.Context, parentJobID string, fn func(ctx context.Context) error) (bool, error) {
	return ps.withTryAdvisoryLock(ctx, "trigger_submission:"+parentJobID, fn)
}

func (ps PostgresDbStore) withTryAdvisoryLock(ctx context.Context, key string, fn func(ctx context.Context) error) (bool, error) {
	if tx, ok := ctx.Value(ctxkey.TxKey()).(*gorm.DB); ok && tx != nil {
		var acquired bool
		if err := tx.Raw("SELECT pg_try_advisory_xact_lock(hashtextextended(?, 0))", key).Scan(&acquired).Error; err != nil {
			return false, fmt.Errorf("acquiring the lock %s: %w", key, err)
		}
		if !acquired {
			return false, nil
		}
		return true, fn(ctx)
	}
	sqlDB, err := ps.getDB(ctx).DB()
	if err != nil {
		return false, err
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return false, fmt.Errorf("acquiring the lock %s: %w", key, err)
	}
	defer conn.Close()
	var acquired bool
	if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1, 0))", key).Scan(&acquired); err != nil {
		// The server can have given the lock to a call that was cancelled.
		// Close the session, so the lock cannot stay.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return false, fmt.Errorf("acquiring the lock %s: %w", key, err)
	}
	if !acquired {
		return false, nil
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(unlockCtx, "SELECT pg_advisory_unlock(hashtextextended($1, 0))", key); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	return true, fn(ctx)
}

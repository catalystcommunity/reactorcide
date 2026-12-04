-- +goose Up
ALTER TABLE ci_events
    ADD COLUMN checks_pending_since timestamptz,
    ADD COLUMN checks_next_retry_at timestamptz,
    ADD COLUMN checks_retries integer NOT NULL DEFAULT 0,
    ADD COLUMN checks_publish_error text NOT NULL DEFAULT '';

CREATE INDEX ci_events_checks_pending ON ci_events (checks_next_retry_at, event_id)
    WHERE checks_pending_since IS NOT NULL;

-- +goose Down
DROP INDEX ci_events_checks_pending;
ALTER TABLE ci_events DROP COLUMN checks_publish_error, DROP COLUMN checks_retries,
    DROP COLUMN checks_next_retry_at, DROP COLUMN checks_pending_since;

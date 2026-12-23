-- +goose Up
-- One run of a pull request command (docs/organizations-and-ci-policy.md
-- "Result of a slow command"). A command can take longer than the HTTP
-- gateway waits, so the coordinator records the run, and the operator can
-- read its result with the run ID.
--
-- dedupe_key names the same command of the same person. While a run with
-- the key is running, a second identical command joins it.
--
-- source_object is the provider object (for example a comment) that gave the
-- command. A redelivery of the object does not run the command again.
CREATE TABLE pr_command_runs (
    run_id uuid PRIMARY KEY DEFAULT generate_ulid(),
    org_id uuid NOT NULL REFERENCES organizations(org_id) ON DELETE CASCADE,
    project_id uuid NOT NULL REFERENCES projects(project_id) ON DELETE CASCADE,
    pr_number integer NOT NULL,
    command text NOT NULL,
    channel text NOT NULL,
    dedupe_key text NOT NULL,
    source_object text,
    state text NOT NULL DEFAULT 'running' CHECK (state IN ('running', 'done', 'failed', 'interrupted')),
    error_code text NOT NULL DEFAULT '',
    message text NOT NULL DEFAULT '',
    result jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    heartbeat_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz
);
CREATE UNIQUE INDEX pr_command_runs_running_idx ON pr_command_runs (dedupe_key) WHERE state = 'running';
CREATE UNIQUE INDEX pr_command_runs_source_idx ON pr_command_runs (project_id, source_object)
    WHERE source_object IS NOT NULL AND state IN ('running', 'done');
CREATE INDEX pr_command_runs_created_idx ON pr_command_runs (created_at);

-- Memory-backed scratch directories of a job: a JSON list of
-- {"path", "size"} (docs/runtime-behavior.md "Memory-backed scratch").
ALTER TABLE jobs ADD COLUMN resource_memory_scratch jsonb;

-- +goose Down
ALTER TABLE jobs DROP COLUMN IF EXISTS resource_memory_scratch;
DROP TABLE IF EXISTS pr_command_runs;

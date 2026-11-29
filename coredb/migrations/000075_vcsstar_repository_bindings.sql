-- +goose Up
-- VCSStar repository bindings (docs/vcsstar.md).
--
-- A binding connects one project to one repository of the configured VCSStar
-- instance (REACTORCIDE_VCS_VCSSTAR_URL). The VCSStar webhook of the project
-- (/api/v1/webhooks/vcsstar/<project_id>) is accepted only for the bound
-- repository. When the binding is active, VCSStar is the event source of the
-- project: pull request, push, comment and review deliveries of the GitHub
-- or GitLab mirror of the project are ignored, so a change that VCSStar
-- mirrors does not start a second evaluation.
CREATE TABLE vcsstar_repository_bindings (
    project_id uuid PRIMARY KEY REFERENCES projects(project_id) ON DELETE CASCADE,
    -- The host of the instance, lowercase (for example vcsstar.example.com).
    instance text NOT NULL CHECK (instance <> '' AND instance = lower(instance)),
    org text NOT NULL CHECK (org <> ''),
    repo text NOT NULL CHECK (repo <> ''),
    -- False: deliveries are verified and recorded, and nothing runs. The
    -- mirror stays the event source.
    active boolean NOT NULL DEFAULT true,
    -- vcsstar: jobs clone the bound repository from VCSStar. project: jobs
    -- clone the repository URL of the project (the mirror). A fork head is
    -- always cloned from VCSStar.
    checkout text NOT NULL DEFAULT 'vcsstar' CHECK (checkout IN ('vcsstar', 'project')),
    -- A push to a branch starts a new evaluation of each open pull request
    -- into that branch. VCSStar moves the base of such a pull request
    -- without a pull request event.
    reevaluate_on_base_move boolean NOT NULL DEFAULT true,
    created_at timestamp with time zone NOT NULL DEFAULT timezone('utc', now()),
    updated_at timestamp with time zone NOT NULL DEFAULT timezone('utc', now())
);
CREATE UNIQUE INDEX vcsstar_repository_bindings_repo_idx
    ON vcsstar_repository_bindings(instance, lower(org), lower(repo));

-- A coordinator-made event: a pull request whose base branch moved on
-- VCSStar without a pull request event.
ALTER TABLE ci_events DROP CONSTRAINT ci_events_source_check;
ALTER TABLE ci_events ADD CONSTRAINT ci_events_source_check
    CHECK (source IN ('webhook', 'schedule', 'manual', 'retry', 'approval', 'rerun', 'base_moved'));

-- +goose Down
UPDATE ci_events SET source = 'approval' WHERE source = 'base_moved';
ALTER TABLE ci_events DROP CONSTRAINT ci_events_source_check;
ALTER TABLE ci_events ADD CONSTRAINT ci_events_source_check
    CHECK (source IN ('webhook', 'schedule', 'manual', 'retry', 'approval', 'rerun'));
DROP TABLE IF EXISTS vcsstar_repository_bindings;

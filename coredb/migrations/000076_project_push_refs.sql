-- +goose Up
ALTER TABLE projects ADD COLUMN push_refs text[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE projects DROP COLUMN push_refs;

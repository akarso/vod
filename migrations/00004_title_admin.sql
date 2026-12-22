-- +goose Up
-- version: optimistic locking for the admin panel (every change bumps it).
-- first_published_at: set on the first publication, never cleared; locks the slug.
ALTER TABLE titles
    ADD COLUMN version            int NOT NULL DEFAULT 1,
    ADD COLUMN first_published_at timestamptz;
UPDATE titles SET first_published_at = now() WHERE published;

-- +goose Down
ALTER TABLE titles DROP COLUMN first_published_at, DROP COLUMN version;

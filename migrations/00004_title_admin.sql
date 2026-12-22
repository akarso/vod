-- +goose Up
-- version: optimistic locking for the admin panel (every change bumps it).
-- first_published_at: set on the first publication, never cleared; locks the slug.
-- panel_edited_at: last change made in the admin panel; media:import leaves such titles
-- alone unless forced (and a forced import clears it).
ALTER TABLE titles
    ADD COLUMN version            int NOT NULL DEFAULT 1,
    ADD COLUMN first_published_at timestamptz,
    ADD COLUMN panel_edited_at    timestamptz;
UPDATE titles SET first_published_at = now() WHERE published;

-- +goose Down
ALTER TABLE titles DROP COLUMN panel_edited_at, DROP COLUMN first_published_at, DROP COLUMN version;

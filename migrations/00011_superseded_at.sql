-- +goose Up
-- The grace period (S5 PR 2b): a superseded recording's stream stays for
-- running sessions until superseded_at + stream_grace. No backfill: an
-- empty date is past the grace period.
ALTER TABLE assets ADD COLUMN superseded_at timestamptz NULL;

-- +goose Down
ALTER TABLE assets DROP COLUMN superseded_at;

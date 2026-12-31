-- +goose Up
-- S5 PR 3a: a viewer's right to watch a title. A free_offer row is taken
-- when a viewer first starts a free title and counts only while the title
-- stays free; an admin row (later) counts whatever the switch. RESTRICT:
-- a title or account with rights is not deleted by accident.
CREATE TABLE entitlements (
  id uuid PRIMARY KEY,
  account_id uuid NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
  title_id uuid NOT NULL REFERENCES titles (id) ON DELETE RESTRICT,
  source text NOT NULL CHECK (source IN ('free_offer', 'admin')),
  created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  expires_at timestamptz NULL
);
-- One free_offer row per viewer and title, even under parallel starts.
CREATE UNIQUE INDEX entitlements_one_free_offer ON entitlements (account_id, title_id) WHERE source = 'free_offer';
-- Valid asks about every source.
CREATE INDEX entitlements_account_title ON entitlements (account_id, title_id);

-- +goose Down
DROP TABLE entitlements;

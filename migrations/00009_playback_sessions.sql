-- +goose Up
-- Playback sessions (S5): one per opening of a player. The id goes into
-- every stream link and nginx's log; renewals re-check access against it.
CREATE TABLE playback_sessions (
    id         text PRIMARY KEY CHECK (length(id) = 22),
    kind       text NOT NULL CHECK (kind IN ('preview', 'viewer')),
    account_id uuid NOT NULL REFERENCES users (id),
    title_id   uuid NOT NULL REFERENCES titles (id),
    asset_id   uuid NOT NULL REFERENCES assets (id),
    stream_dir text NOT NULL,
    created_at timestamptz NOT NULL
);
-- new sessions per account per hour
CREATE INDEX playback_sessions_account_created ON playback_sessions (account_id, created_at);

-- +goose Down
DROP TABLE playback_sessions;

-- +goose Up
-- Versioned stream directories (S5 PR 2): every packaging publishes
-- encoded/<asset>/stream-<n> next to the earlier ones, so a running
-- session keeps its directory while a repack or a new recording lands.
-- stream_seq numbers them; "stream" is the directory of recordings
-- packaged before PR 2.
ALTER TABLE assets ADD COLUMN stream_seq int NOT NULL DEFAULT 0;

CREATE TABLE asset_stream_dirs (
    asset_id   uuid NOT NULL REFERENCES assets (id) ON DELETE CASCADE,
    dir        text NOT NULL CHECK (dir ~ '^stream(-[1-9][0-9]{0,8})?$'),
    state      text NOT NULL CHECK (state IN ('pending', 'current', 'retired')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    retired_at timestamptz NULL,
    PRIMARY KEY (asset_id, dir)
);
-- the directory new sessions get
CREATE UNIQUE INDEX asset_stream_dirs_one_current ON asset_stream_dirs (asset_id) WHERE state = 'current';

INSERT INTO asset_stream_dirs (asset_id, dir, state)
SELECT id, 'stream', 'current' FROM assets WHERE state = 'ready';

-- +goose Down
DROP TABLE asset_stream_dirs;
ALTER TABLE assets DROP COLUMN stream_seq;

-- +goose Up
-- Encoding of uploaded recordings (S4 PR 3). A job is one attempt; the
-- encoder process holds a lease on a running job and renews it while it
-- works. An expired lease puts the job back in the queue.
ALTER TABLE assets DROP CONSTRAINT assets_state_check;
ALTER TABLE assets ADD CONSTRAINT assets_state_check CHECK (state IN ('uploaded', 'encoded', 'superseded'));
ALTER TABLE assets
    ADD COLUMN duration_ms bigint,
    ADD COLUMN width       int,
    ADD COLUMN height      int,
    ADD COLUMN has_audio   boolean;

-- asset_renditions: the encoded quality rungs of an asset.
CREATE TABLE asset_renditions (
    asset_id     uuid NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
    name         text NOT NULL,
    width        int  NOT NULL,
    height       int  NOT NULL,
    bitrate_kbps int  NOT NULL,
    PRIMARY KEY (asset_id, name)
);

CREATE TABLE encoding_jobs (
    id               uuid PRIMARY KEY,
    asset_id         uuid NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
    state            text NOT NULL CHECK (state IN ('queued', 'running', 'succeeded', 'failed', 'cancelled')),
    progress         real NOT NULL DEFAULT 0,
    eta_seconds      int,
    error_code       text,
    error_detail     text,
    cancel_requested boolean NOT NULL DEFAULT false,
    lease_owner      text,
    lease_token      uuid,
    lease_until      timestamptz,
    interruptions    int NOT NULL DEFAULT 0,
    created_by       uuid,
    created_at       timestamptz NOT NULL DEFAULT now(),
    started_at       timestamptz,
    finished_at      timestamptz
);
-- At most one waiting or running job per asset.
CREATE UNIQUE INDEX encoding_jobs_one_active ON encoding_jobs (asset_id) WHERE state IN ('queued', 'running');
CREATE INDEX encoding_jobs_state_created ON encoding_jobs (state, created_at);
CREATE INDEX encoding_jobs_asset_created ON encoding_jobs (asset_id, created_at DESC);

-- encoder_instances: heartbeat of each running encoder process.
CREATE TABLE encoder_instances (
    owner   text PRIMARY KEY,
    seen_at timestamptz NOT NULL
);

-- Recordings uploaded before this migration: queue the current one of each title.
INSERT INTO encoding_jobs (id, asset_id, state, created_by, created_at)
SELECT gen_random_uuid(), cur.id, 'queued', cur.uploaded_by, now()
FROM (
    SELECT DISTINCT ON (title_id) id, state, uploaded_by
    FROM assets
    WHERE state <> 'superseded'
    ORDER BY title_id, created_at DESC, id DESC
) cur
WHERE cur.state = 'uploaded';

-- +goose Down
DROP TABLE encoder_instances;
DROP TABLE encoding_jobs;
DROP TABLE asset_renditions;
ALTER TABLE assets
    DROP COLUMN duration_ms,
    DROP COLUMN width,
    DROP COLUMN height,
    DROP COLUMN has_audio;
UPDATE assets SET state = 'uploaded' WHERE state = 'encoded';
ALTER TABLE assets DROP CONSTRAINT assets_state_check;
ALTER TABLE assets ADD CONSTRAINT assets_state_check CHECK (state IN ('uploaded', 'superseded'));

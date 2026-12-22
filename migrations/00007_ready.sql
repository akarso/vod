-- +goose Up
-- Packaging (S4 PR 4). A packaged recording is ready: viewers can watch it.
-- A title has at most one ready recording; a newer upload keeps it until
-- the new one is ready itself.
ALTER TABLE assets DROP CONSTRAINT assets_state_check;
ALTER TABLE assets ADD CONSTRAINT assets_state_check CHECK (state IN ('uploaded', 'encoded', 'ready', 'superseded'));
CREATE UNIQUE INDEX assets_one_ready ON assets (title_id) WHERE state = 'ready';

-- Recordings encoded before this migration: queue packaging for the current
-- one of each title, unless it has a job waiting or running.
INSERT INTO encoding_jobs (id, asset_id, state, created_by, created_at)
SELECT gen_random_uuid(), cur.id, 'queued', cur.uploaded_by, now()
FROM (
    SELECT DISTINCT ON (title_id) id, state, uploaded_by
    FROM assets
    WHERE state <> 'superseded'
    ORDER BY title_id, created_at DESC, id DESC
) cur
WHERE cur.state = 'encoded'
  AND NOT EXISTS (SELECT 1 FROM encoding_jobs j WHERE j.asset_id = cur.id AND j.state IN ('queued', 'running'));

-- +goose Down
UPDATE assets SET state = 'encoded' WHERE state = 'ready';
DROP INDEX assets_one_ready;
ALTER TABLE assets DROP CONSTRAINT assets_state_check;
ALTER TABLE assets ADD CONSTRAINT assets_state_check CHECK (state IN ('uploaded', 'encoded', 'superseded'));

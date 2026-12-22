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
-- Stop the encoder first. A PR 3 encoder would encode an encoded recording
-- again (hours): cancel the jobs that would only package.
UPDATE assets SET state = 'encoded' WHERE state = 'ready';
UPDATE encoding_jobs SET state = 'cancelled', error_code = 'cancelled', finished_at = now(),
    lease_owner = NULL, lease_token = NULL, lease_until = NULL, eta_seconds = NULL
WHERE state IN ('queued', 'running')
  AND asset_id IN (SELECT id FROM assets WHERE state = 'encoded');
DROP INDEX assets_one_ready;
ALTER TABLE assets DROP CONSTRAINT assets_state_check;
ALTER TABLE assets ADD CONSTRAINT assets_state_check CHECK (state IN ('uploaded', 'encoded', 'superseded'));

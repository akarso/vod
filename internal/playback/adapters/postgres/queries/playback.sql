-- name: CreateSession :exec
INSERT INTO playback_sessions (id, kind, account_id, title_id, asset_id, stream_dir, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: GetSession :many
SELECT id, kind, account_id, title_id, asset_id, stream_dir, created_at
FROM playback_sessions WHERE id = $1;

-- name: CountSessionsSince :one
SELECT count(*) FROM playback_sessions WHERE account_id = $1 AND created_at >= $2;

-- name: PlayingRecording :many
SELECT id FROM assets WHERE title_id = $1 AND state = 'ready';

-- name: RecordingState :many
SELECT state, title_id FROM assets WHERE id = $1;

-- name: ReadyAssets :many
SELECT id FROM assets WHERE state = 'ready' ORDER BY id;

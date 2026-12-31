-- name: CreateSession :exec
INSERT INTO playback_sessions (id, kind, account_id, title_id, asset_id, stream_dir, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: GetSession :many
SELECT id, kind, account_id, title_id, asset_id, stream_dir, created_at
FROM playback_sessions WHERE id = $1;

-- name: LockAccountSessions :exec
-- Class 3 (identity uses 1 and 2): one new session per account at a time.
SELECT pg_advisory_xact_lock(3, hashtext(@account_id::text));

-- name: CountSessionsSince :one
SELECT count(*) FROM playback_sessions WHERE account_id = $1 AND created_at >= $2;

-- name: TitlePublished :one
SELECT EXISTS (SELECT 1 FROM titles WHERE id = $1 AND published)::boolean;

-- name: PlayingRecording :many
SELECT a.id, d.dir FROM assets a
JOIN asset_stream_dirs d ON d.asset_id = a.id AND d.state = 'current'
WHERE a.title_id = $1 AND a.state = 'ready';

-- name: SessionStream :many
SELECT (a.state = 'ready' OR (a.state = 'superseded'
          AND COALESCE(a.superseded_at + sqlc.arg(grace_us)::bigint * interval '1 microsecond' > clock_timestamp(), false)))::bool AS asset_ok,
       COALESCE(d.state = 'current' OR (d.state = 'retired'
          AND COALESCE(d.retired_at + sqlc.arg(grace_us)::bigint * interval '1 microsecond' > clock_timestamp(), false)), false)::bool AS dir_ok
FROM assets a
LEFT JOIN asset_stream_dirs d ON d.asset_id = a.id AND d.dir = sqlc.arg(dir)
WHERE a.id = sqlc.arg(id);

-- name: ReadyAssets :many
SELECT a.id, COALESCE(d.dir, '')::text AS dir FROM assets a
LEFT JOIN asset_stream_dirs d ON d.asset_id = a.id AND d.state = 'current'
WHERE a.state = 'ready' ORDER BY a.id;

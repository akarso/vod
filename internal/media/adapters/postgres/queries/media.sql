-- name: InsertAsset :many
INSERT INTO assets (id, title_id, state, original_key, original_name, size_bytes, upload_id, uploaded_by, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (upload_id) DO NOTHING
RETURNING id;

-- name: SupersedeOthers :many
UPDATE assets SET state = 'superseded', superseded_at = clock_timestamp()
WHERE title_id = $1 AND id <> $2 AND state NOT IN ('superseded', 'ready')
RETURNING id, title_id, state, original_key, original_name, size_bytes, upload_id, uploaded_by, created_at, duration_ms, width, height, has_audio, subtitles_rev, stream_seq, superseded_at;

-- name: LockTitle :exec
-- Title-wide changes of assets (a new upload, a recording becoming ready)
-- take the title row first, then assets, then jobs. The row exists before
-- the title's first asset does. NO KEY UPDATE: inserts that only check
-- the foreign key are not blocked.
SELECT id FROM titles WHERE id = $1 FOR NO KEY UPDATE;

-- name: PlayingAsset :many
SELECT id, title_id, state, original_key, original_name, size_bytes, upload_id, uploaded_by, created_at, duration_ms, width, height, has_audio, subtitles_rev, stream_seq, superseded_at
FROM assets WHERE title_id = $1 AND state = 'ready';

-- name: CurrentAsset :many
SELECT id, title_id, state, original_key, original_name, size_bytes, upload_id, uploaded_by, created_at, duration_ms, width, height, has_audio, subtitles_rev, stream_seq, superseded_at
FROM assets
WHERE title_id = $1 AND state <> 'superseded'
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: KnownKeys :many
SELECT original_key FROM assets WHERE original_key = ANY($1::text[]) AND state <> 'superseded';

-- name: TitleExists :one
SELECT EXISTS (SELECT 1 FROM titles WHERE id = $1);

-- name: SavedSize :many
SELECT size_bytes FROM assets WHERE upload_id = $1;

-- name: GetAsset :many
SELECT id, title_id, state, original_key, original_name, size_bytes, upload_id, uploaded_by, created_at, duration_ms, width, height, has_audio, subtitles_rev, stream_seq, superseded_at
FROM assets WHERE id = $1;

-- name: LockAsset :many
SELECT id, title_id, state, original_key, original_name, size_bytes, upload_id, uploaded_by, created_at, duration_ms, width, height, has_audio, subtitles_rev, stream_seq, superseded_at
FROM assets WHERE id = $1 FOR UPDATE;

-- name: MarkAssetEncoded :exec
UPDATE assets SET state = 'encoded', duration_ms = $2, width = $3, height = $4, has_audio = $5
WHERE id = $1;

-- name: MarkAssetReady :exec
UPDATE assets SET state = 'ready' WHERE id = $1;

-- name: SupersedeOthersForReady :many
UPDATE assets SET state = 'superseded', superseded_at = clock_timestamp()
WHERE title_id = $1 AND id <> $2 AND state <> 'superseded'
RETURNING id, title_id, state, original_key, original_name, size_bytes, upload_id, uploaded_by, created_at, duration_ms, width, height, has_audio, subtitles_rev, stream_seq, superseded_at;

-- name: InsertRendition :exec
INSERT INTO asset_renditions (asset_id, name, width, height, bitrate_kbps)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (asset_id, name) DO UPDATE SET width = EXCLUDED.width, height = EXCLUDED.height, bitrate_kbps = EXCLUDED.bitrate_kbps;

-- name: Renditions :many
SELECT name, width, height, bitrate_kbps FROM asset_renditions
WHERE asset_id = $1 ORDER BY height DESC, name;

-- name: TitleIDBySlug :many
SELECT id FROM titles WHERE slug = $1;

-- name: PlayingTitles :many
SELECT t.id, t.slug FROM titles t
WHERE EXISTS (SELECT 1 FROM assets a WHERE a.title_id = t.id AND a.state = 'ready')
ORDER BY t.slug;

-- name: HeldStreamDirs :many
-- Directories kept for running sessions: retired ones, and every one of a
-- superseded recording (it goes whole, from its superseded_at). free_from
-- is the date + delete_after; an empty date is now.
SELECT d.asset_id, d.dir,
  COALESCE(CASE WHEN a.state = 'superseded' THEN a.superseded_at ELSE d.retired_at END
    + sqlc.arg(delete_after_us)::bigint * interval '1 microsecond', clock_timestamp())::timestamptz AS free_from
FROM asset_stream_dirs d JOIN assets a ON a.id = d.asset_id
WHERE d.state = 'retired' OR a.state = 'superseded'
ORDER BY d.asset_id, d.dir;

-- name: SweepAssets :many
SELECT id, state,
       (state = 'superseded' AND COALESCE(superseded_at + sqlc.arg(delete_after_us)::bigint * interval '1 microsecond' < clock_timestamp(), true))::bool AS expired
FROM assets WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: SweepDirs :many
SELECT asset_id, dir, state,
       (CASE state
          WHEN 'retired' THEN COALESCE(retired_at + sqlc.arg(delete_after_us)::bigint * interval '1 microsecond' < clock_timestamp(), true)
          WHEN 'pending' THEN created_at + sqlc.arg(orphan_us)::bigint * interval '1 microsecond' < clock_timestamp()
          ELSE false
        END)::bool AS expired
FROM asset_stream_dirs WHERE asset_id = ANY(sqlc.arg(ids)::uuid[]);

-- name: DeleteExpiredStreamDirRow :execrows
DELETE FROM asset_stream_dirs
WHERE asset_id = sqlc.arg(asset_id) AND dir = sqlc.arg(dir) AND (
      (state = 'retired' AND COALESCE(retired_at + sqlc.arg(delete_after_us)::bigint * interval '1 microsecond' < clock_timestamp(), true))
   OR (state = 'pending' AND created_at + sqlc.arg(orphan_us)::bigint * interval '1 microsecond' < clock_timestamp()));

-- name: DeleteStreamDirRows :exec
DELETE FROM asset_stream_dirs d USING assets a
WHERE a.id = d.asset_id AND d.asset_id = $1 AND a.state = 'superseded';

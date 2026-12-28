-- name: UpsertSubtitle :exec
INSERT INTO asset_subtitles (asset_id, lang, body, cues, last_end_ms, uploaded_by, updated_at, copied_from)
VALUES ($1, $2, $3, $4, $5, $6, clock_timestamp(), $7)
ON CONFLICT (asset_id, lang) DO UPDATE SET body = EXCLUDED.body, cues = EXCLUDED.cues,
    last_end_ms = EXCLUDED.last_end_ms, uploaded_by = EXCLUDED.uploaded_by, updated_at = EXCLUDED.updated_at,
    copied_from = EXCLUDED.copied_from;

-- name: DeleteSubtitle :execrows
DELETE FROM asset_subtitles WHERE asset_id = $1 AND lang = $2;

-- name: BumpSubtitlesRev :exec
UPDATE assets SET subtitles_rev = subtitles_rev + 1 WHERE id = $1;

-- name: ListSubtitleInfo :many
SELECT lang, cues, updated_at, copied_from FROM asset_subtitles WHERE asset_id = $1 ORDER BY lang;

-- name: SubtitleBodies :many
SELECT lang, body, last_end_ms FROM asset_subtitles WHERE asset_id = $1 ORDER BY lang;

-- name: SubtitlesRevShared :many
SELECT subtitles_rev FROM assets WHERE id = $1 FOR SHARE;

-- name: OlderWithSubtitles :many
-- The newest asset of the same title, older than $1, with subtitles.
SELECT a.id FROM assets a JOIN assets t ON t.id = $1
WHERE a.title_id = t.title_id AND (a.created_at, a.id) < (t.created_at, t.id)
  AND EXISTS (SELECT 1 FROM asset_subtitles s WHERE s.asset_id = a.id)
ORDER BY a.created_at DESC, a.id DESC
LIMIT 1;

-- name: CopySubtitlesFrom :execrows
INSERT INTO asset_subtitles (asset_id, lang, body, cues, last_end_ms, uploaded_by, updated_at, copied_from)
SELECT sqlc.arg(to_id)::uuid, src.lang, src.body, src.cues, src.last_end_ms, sqlc.narg(by)::uuid, clock_timestamp(), src.asset_id
FROM asset_subtitles src WHERE src.asset_id = sqlc.arg(from_id)::uuid
ON CONFLICT (asset_id, lang) DO UPDATE SET body = EXCLUDED.body, cues = EXCLUDED.cues,
    last_end_ms = EXCLUDED.last_end_ms, uploaded_by = EXCLUDED.uploaded_by, updated_at = EXCLUDED.updated_at,
    copied_from = EXCLUDED.copied_from;

-- name: CopiesOf :many
-- Recordings, not superseded, holding subtitles copied from $1.
SELECT a.id, a.duration_ms FROM assets a
WHERE a.state <> 'superseded'
  AND EXISTS (SELECT 1 FROM asset_subtitles s WHERE s.asset_id = a.id AND s.copied_from = $1)
ORDER BY a.created_at, a.id
FOR UPDATE;

-- name: SubtitleSource :many
-- Where the asset's subtitles in lang came from: NULL when uploaded for it.
SELECT copied_from FROM asset_subtitles WHERE asset_id = $1 AND lang = $2;

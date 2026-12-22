-- name: InsertAsset :many
INSERT INTO assets (id, title_id, state, original_key, original_name, size_bytes, upload_id, uploaded_by, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (upload_id) DO NOTHING
RETURNING id;

-- name: SupersedeOthers :many
UPDATE assets SET state = 'superseded'
WHERE title_id = $1 AND id <> $2 AND state <> 'superseded'
RETURNING id, title_id, state, original_key, original_name, size_bytes, upload_id, uploaded_by, created_at;

-- name: CurrentAsset :many
SELECT id, title_id, state, original_key, original_name, size_bytes, upload_id, uploaded_by, created_at
FROM assets
WHERE title_id = $1 AND state <> 'superseded'
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: KnownKeys :many
SELECT original_key FROM assets WHERE original_key = ANY($1::text[]);

-- name: TitleExists :one
SELECT EXISTS (SELECT 1 FROM titles WHERE id = $1);

-- name: SavedSize :many
SELECT size_bytes FROM assets WHERE upload_id = $1;

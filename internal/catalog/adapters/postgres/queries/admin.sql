-- name: AdminListTitles :many
SELECT id, slug, year, duration_min, published, first_published_at, version, updated_at, free_for_viewers
FROM titles ORDER BY updated_at DESC, slug;

-- name: AdminGetTitle :one
SELECT id, slug, year, duration_min, published, first_published_at, version, updated_at, free_for_viewers
FROM titles WHERE id = $1;

-- name: AdminLockTitle :one
SELECT slug, published, version, (first_published_at IS NOT NULL)::boolean AS slug_locked FROM titles WHERE id = $1 FOR UPDATE;

-- name: AdminInsertTitle :exec
INSERT INTO titles (id, slug, year, duration_min, panel_edited_at) VALUES ($1, $2, $3, $4, now());

-- name: AdminUpdateTitle :exec
UPDATE titles SET slug = $2, year = $3, duration_min = $4 WHERE id = $1;

-- name: AdminSetPublished :exec
UPDATE titles SET published = @published::boolean,
  first_published_at = CASE WHEN @published::boolean THEN COALESCE(first_published_at, now()) ELSE first_published_at END
WHERE id = @id;

-- name: AdminSetFree :exec
UPDATE titles SET free_for_viewers = @free::boolean WHERE id = @id;

-- name: AdminBumpVersion :exec
UPDATE titles SET version = version + 1, updated_at = now(), panel_edited_at = now() WHERE id = $1;

-- name: AdminTitleImagePaths :many
SELECT path FROM title_images WHERE title_id = $1 ORDER BY position;

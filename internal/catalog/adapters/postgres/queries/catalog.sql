-- name: ListPublishedTitles :many
SELECT id, slug, kind, year, duration_min FROM titles
WHERE published ORDER BY year DESC, slug;

-- name: ListPublishedTitlesByCollection :many
SELECT t.id, t.slug, t.kind, t.year, t.duration_min FROM titles t
JOIN collection_titles ct ON ct.title_id = t.id
JOIN collections c ON c.id = ct.collection_id
WHERE t.published AND c.slug = $1 ORDER BY ct.position, t.slug;

-- name: GetPublishedTitle :one
SELECT id, slug, kind, year, duration_min FROM titles WHERE published AND slug = $1;

-- name: TitleTranslations :many
SELECT title_id, locale, name, synopsis FROM title_translations WHERE title_id = ANY($1::uuid[]);

-- name: TitleImages :many
SELECT title_id, path FROM title_images WHERE title_id = ANY($1::uuid[]) ORDER BY title_id, position;

-- name: TitleCredits :many
SELECT tc.title_id, c.name, tc.role FROM title_contributors tc
JOIN contributors c ON c.id = tc.contributor_id
WHERE tc.title_id = ANY($1::uuid[]) ORDER BY tc.title_id, tc.position, c.name;

-- name: TitleCollections :many
SELECT ct.title_id, c.id AS collection_id, c.slug FROM collection_titles ct
JOIN collections c ON c.id = ct.collection_id
WHERE ct.title_id = ANY($1::uuid[]) ORDER BY ct.title_id, c.position, c.slug;

-- name: CollectionTranslations :many
SELECT collection_id, locale, name FROM collection_translations WHERE collection_id = ANY($1::uuid[]);

-- name: ListCollectionsWithPublished :many
SELECT c.id, c.slug FROM collections c
WHERE EXISTS (SELECT 1 FROM collection_titles ct JOIN titles t ON t.id = ct.title_id WHERE ct.collection_id = c.id AND t.published)
ORDER BY c.position, c.slug;

-- name: GetCollectionBySlug :one
SELECT id, slug FROM collections WHERE slug = $1;

-- name: UpsertTitle :one
-- A new title takes published and free_for_viewers from the file; an
-- existing one keeps its own (the admin panel owns both), and its version
-- is bumped.
INSERT INTO titles (id, slug, kind, year, duration_min, published, first_published_at, free_for_viewers)
VALUES ($1, $2, $3, $4, $5, $6, CASE WHEN $6::boolean THEN now() END, $7)
ON CONFLICT (slug) DO UPDATE SET kind = EXCLUDED.kind, year = EXCLUDED.year,
  duration_min = EXCLUDED.duration_min, version = titles.version + 1, updated_at = now(),
  panel_edited_at = NULL
RETURNING id;

-- name: ImportTitleState :one
SELECT id, (panel_edited_at IS NOT NULL)::boolean AS panel_edited FROM titles WHERE slug = $1;

-- name: DeleteTitleTranslations :exec
DELETE FROM title_translations WHERE title_id = $1;
-- name: InsertTitleTranslation :exec
INSERT INTO title_translations (title_id, locale, name, synopsis) VALUES ($1, $2, $3, $4);

-- name: DeleteTitleImages :exec
DELETE FROM title_images WHERE title_id = $1;
-- name: InsertTitleImage :exec
INSERT INTO title_images (title_id, position, path) VALUES ($1, $2, $3);

-- name: DeleteTitleContributors :exec
DELETE FROM title_contributors WHERE title_id = $1;
-- name: UpsertContributor :one
INSERT INTO contributors (id, slug, name) VALUES ($1, $2, $3)
ON CONFLICT (slug) DO UPDATE SET name = EXCLUDED.name RETURNING id;
-- name: InsertTitleContributor :exec
INSERT INTO title_contributors (title_id, contributor_id, role, position) VALUES ($1, $2, $3, $4);

-- name: UpsertCollection :one
INSERT INTO collections (id, slug, position) VALUES ($1, $2, $3)
ON CONFLICT (slug) DO UPDATE SET position = EXCLUDED.position RETURNING id;
-- name: DeleteCollectionTranslations :exec
DELETE FROM collection_translations WHERE collection_id = $1;
-- name: InsertCollectionTranslation :exec
INSERT INTO collection_translations (collection_id, locale, name) VALUES ($1, $2, $3);
-- name: DeleteCollectionTitles :exec
DELETE FROM collection_titles WHERE collection_id = $1;
-- name: InsertCollectionTitle :exec
INSERT INTO collection_titles (collection_id, title_id, position) VALUES ($1, $2, $3);

-- name: ListSitemapTitles :many
SELECT t.slug, COALESCE(array_agg(tt.locale ORDER BY tt.locale) FILTER (WHERE tt.name <> ''), '{}')::text[] AS locales
FROM titles t LEFT JOIN title_translations tt ON tt.title_id = t.id
WHERE t.published GROUP BY t.id, t.slug ORDER BY t.slug;

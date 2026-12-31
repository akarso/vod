-- +goose Up
-- S5 PR 3a: a title the admin marked free may be watched by any signed-in
-- viewer. Off by default; the panel owns it, the seed file sets it on
-- insert only.
ALTER TABLE titles ADD COLUMN free_for_viewers boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE titles DROP COLUMN free_for_viewers;

-- +goose Up
-- S5 PR 3a: where a viewer returns after signing in (a player page,
-- checked again before the redirect). NULL: the account page.
ALTER TABLE login_links ADD COLUMN next text NULL;

-- +goose Down
ALTER TABLE login_links DROP COLUMN next;

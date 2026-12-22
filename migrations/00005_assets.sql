-- +goose Up
-- assets: recordings uploaded in the admin panel, one current per title
-- (its newest row that is not superseded). upload_id is the tus upload id:
-- a repeated finish of the same upload finds its row and changes nothing.
CREATE TABLE assets (
    id            uuid PRIMARY KEY,
    title_id      uuid NOT NULL REFERENCES titles(id) ON DELETE RESTRICT,
    state         text NOT NULL CHECK (state IN ('uploaded', 'superseded')),
    original_key  text NOT NULL,
    original_name text NOT NULL,
    size_bytes    bigint NOT NULL CHECK (size_bytes > 0),
    upload_id     text NOT NULL UNIQUE,
    uploaded_by   uuid,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX assets_title_created ON assets (title_id, created_at DESC);

-- +goose Down
DROP TABLE assets;

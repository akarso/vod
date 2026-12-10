-- +goose Up
CREATE TABLE titles (
    id           uuid PRIMARY KEY,
    slug         text        NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
    kind         text        NOT NULL DEFAULT 'performance',
    year         int         NOT NULL DEFAULT 0,  -- 0 = unknown
    duration_min int         NOT NULL DEFAULT 0,  -- 0 = unknown
    published    boolean     NOT NULL DEFAULT false,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE title_translations (
    title_id uuid NOT NULL REFERENCES titles (id) ON DELETE CASCADE,
    locale   text NOT NULL,
    name     text NOT NULL CHECK (name <> ''),
    synopsis text NOT NULL DEFAULT '',
    PRIMARY KEY (title_id, locale)
);

CREATE TABLE contributors (
    id   uuid PRIMARY KEY,
    slug text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
    name text NOT NULL CHECK (name <> '')
);

CREATE TABLE title_contributors (
    title_id       uuid NOT NULL REFERENCES titles (id) ON DELETE CASCADE,
    contributor_id uuid NOT NULL REFERENCES contributors (id),
    role           text NOT NULL,
    position       int  NOT NULL DEFAULT 0,
    PRIMARY KEY (title_id, contributor_id, role)
);

CREATE TABLE collections (
    id       uuid PRIMARY KEY,
    slug     text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
    position int  NOT NULL DEFAULT 0
);

CREATE TABLE collection_translations (
    collection_id uuid NOT NULL REFERENCES collections (id) ON DELETE CASCADE,
    locale        text NOT NULL,
    name          text NOT NULL CHECK (name <> ''),
    PRIMARY KEY (collection_id, locale)
);

CREATE TABLE collection_titles (
    collection_id uuid NOT NULL REFERENCES collections (id) ON DELETE CASCADE,
    title_id      uuid NOT NULL REFERENCES titles (id) ON DELETE CASCADE,
    position      int  NOT NULL DEFAULT 0,
    PRIMARY KEY (collection_id, title_id)
);

CREATE TABLE title_images (
    title_id uuid NOT NULL REFERENCES titles (id) ON DELETE CASCADE,
    position int  NOT NULL,
    path     text NOT NULL CHECK (path <> ''),
    PRIMARY KEY (title_id, position)
);

-- +goose Down
DROP TABLE title_images;
DROP TABLE collection_titles;
DROP TABLE collection_translations;
DROP TABLE collections;
DROP TABLE title_contributors;
DROP TABLE contributors;
DROP TABLE title_translations;
DROP TABLE titles;

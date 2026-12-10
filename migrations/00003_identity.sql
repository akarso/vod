-- +goose Up
CREATE TABLE users (
    id            uuid PRIMARY KEY,
    email         text        NOT NULL UNIQUE CHECK (email <> '' AND email = lower(email)),
    kind          text        NOT NULL CHECK (kind IN ('shell', 'registered')),
    role          text        CHECK (role IN ('admin', 'editor')),  -- NULL = not an admin
    disabled      boolean     NOT NULL DEFAULT false,
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz
);

CREATE TABLE login_links (
    id         uuid PRIMARY KEY,
    email      text        NOT NULL,  -- the account is resolved (or created) when the link is used
    token_hash bytea       NOT NULL UNIQUE,
    scope      text        NOT NULL CHECK (scope IN ('viewer', 'admin')),
    expires_at timestamptz NOT NULL,
    used_at    timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sessions (
    token_hash   bytea       PRIMARY KEY,
    user_id      uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    scope        text        NOT NULL CHECK (scope IN ('viewer', 'admin')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    last_seen_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX sessions_user_idx ON sessions (user_id);

CREATE TABLE link_requests (
    id         bigserial PRIMARY KEY,
    email      text        NOT NULL,
    ip         text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX link_requests_email_idx ON link_requests (email, created_at);
CREATE INDEX link_requests_ip_idx ON link_requests (ip, created_at);

-- +goose Down
DROP TABLE link_requests;
DROP TABLE sessions;
DROP TABLE login_links;
DROP TABLE users;

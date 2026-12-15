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
    send_failed_at timestamptz,  -- the mail may not have arrived: the link stays valid, but holds no cooldown
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX login_links_cooldown_idx ON login_links (email, scope, created_at) WHERE used_at IS NULL AND send_failed_at IS NULL;
CREATE INDEX login_links_expires_idx ON login_links (expires_at);                       -- purge
CREATE INDEX login_links_used_idx ON login_links (used_at) WHERE used_at IS NOT NULL;   -- purge

CREATE TABLE sessions (
    token_hash   bytea       PRIMARY KEY,
    user_id      uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    scope        text        NOT NULL CHECK (scope IN ('viewer', 'admin')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    last_seen_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX sessions_user_idx ON sessions (user_id);
CREATE INDEX sessions_expires_idx ON sessions (expires_at); -- purge

CREATE TABLE link_requests (
    id         bigserial PRIMARY KEY,
    email      text        NOT NULL,
    ip         text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX link_requests_email_idx ON link_requests (email, created_at);
CREATE INDEX link_requests_ip_idx ON link_requests (ip, created_at);
CREATE INDEX link_requests_created_idx ON link_requests (created_at); -- purge

-- +goose Down
DROP TABLE link_requests;
DROP TABLE sessions;
DROP TABLE login_links;
DROP TABLE users;

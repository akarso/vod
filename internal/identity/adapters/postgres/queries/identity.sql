-- name: UserByEmail :one
SELECT id, email, kind, role, disabled FROM users WHERE email = $1;

-- name: InsertShellOrGet :one
INSERT INTO users (id, email, kind) VALUES ($1, $2, $3)
ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email
RETURNING id, email, kind, role, disabled;

-- name: UpsertAdminUser :one
INSERT INTO users (id, email, kind, role) VALUES ($1, $2, 'registered', $3)
ON CONFLICT (email) DO UPDATE SET role = EXCLUDED.role, disabled = false
RETURNING id, email, kind, role, disabled, (xmax = 0) AS created;

-- name: InsertLoginLink :exec
INSERT INTO login_links (id, email, token_hash, scope, expires_at, created_at, next) VALUES ($1, $2, $3, $4, $5, $6, NULLIF(@next::text, ''));

-- name: ConsumeLoginLink :one
UPDATE login_links SET used_at = $3
WHERE token_hash = $1 AND scope = $2 AND used_at IS NULL AND expires_at > $3
RETURNING email, COALESCE(next, '')::text AS next;

-- name: UserByID :one
SELECT id, email, kind, role, disabled FROM users WHERE id = $1;

-- name: PromoteToRegistered :exec
UPDATE users SET kind = 'registered' WHERE id = $1 AND kind = 'shell';

-- name: TouchLastLogin :exec
UPDATE users SET last_login_at = $2 WHERE id = $1;

-- name: InsertSession :exec
INSERT INTO sessions (token_hash, user_id, scope, created_at, expires_at, last_seen_at) VALUES ($1, $2, $3, $4, $5, $4);

-- name: SessionUser :one
SELECT u.id, u.email, u.kind, u.role, u.disabled
FROM sessions s JOIN users u ON u.id = s.user_id
WHERE s.token_hash = $1 AND s.scope = $2 AND s.expires_at > $3;

-- name: DeleteSession :exec
DELETE FROM sessions WHERE token_hash = $1;

-- name: InsertLinkRequest :exec
INSERT INTO link_requests (email, ip, created_at) VALUES ($1, $2, $3);

-- name: CountLinkRequests :one
SELECT count(*) FILTER (WHERE email = $1) AS by_email,
       count(*) FILTER (WHERE ip = $2) AS by_ip,
       count(*) FILTER (WHERE email = $1 AND ip = $2) AS by_pair
FROM link_requests WHERE created_at > $3 AND (email = $1 OR ip = $2);

-- name: LockLinkRequestKey :exec
-- Two-key form: the class keeps e-mail and IP keys apart, so they can never collide.
SELECT pg_advisory_xact_lock(sqlc.arg(class)::int4, hashtext(sqlc.arg(key)::text));

-- name: SetLockTimeout :exec
SELECT set_config('lock_timeout', $1::text, true);

-- name: RecentLoginLink :one
SELECT EXISTS (
  SELECT 1 FROM login_links WHERE email = $1 AND scope = $2 AND created_at > $3 AND used_at IS NULL AND send_failed_at IS NULL
) AS recent;

-- Purge deletes by ctid = ANY(ARRAY(...)): a TID scan, where ctid IN (...) is often
-- planned as a semi-join over a sequential scan of the whole table on every batch.

-- name: PurgeLoginLinks :execrows
DELETE FROM login_links WHERE ctid = ANY(ARRAY(
  SELECT l.ctid FROM login_links l WHERE l.expires_at < $1 OR l.used_at < $1 LIMIT $2));

-- name: PurgeSessions :execrows
DELETE FROM sessions WHERE ctid = ANY(ARRAY(
  SELECT x.ctid FROM sessions x WHERE x.expires_at < $1 LIMIT $2));

-- name: PurgeLinkRequests :execrows
DELETE FROM link_requests WHERE ctid = ANY(ARRAY(
  SELECT x.ctid FROM link_requests x WHERE x.created_at < $1 LIMIT $2));

-- name: MarkLinkSendFailed :exec
UPDATE login_links SET send_failed_at = $2 WHERE token_hash = $1 AND used_at IS NULL;

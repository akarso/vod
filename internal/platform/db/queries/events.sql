-- name: InsertDomainEvent :exec
INSERT INTO domain_events (id, type, payload, occurred_at)
VALUES ($1, $2, $3, $4);

-- name: GetDomainEvent :one
SELECT id, type, payload, occurred_at FROM domain_events WHERE id = $1;

-- name: MarkProcessed :execrows
INSERT INTO processed_events (event_id, handler)
VALUES ($1, $2)
ON CONFLICT (event_id, handler) DO NOTHING;

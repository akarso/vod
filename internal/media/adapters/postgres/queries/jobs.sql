-- name: InsertJob :execrows
INSERT INTO encoding_jobs (id, asset_id, state, created_by, created_at, kind)
VALUES ($1, $2, 'queued', $3, clock_timestamp(), sqlc.arg(kind))
ON CONFLICT (asset_id) WHERE state IN ('queued', 'running') DO NOTHING;

-- name: CancelQueuedJobs :many
UPDATE encoding_jobs SET state = 'cancelled', error_code = 'cancelled', finished_at = clock_timestamp()
WHERE asset_id = ANY(sqlc.arg(asset_ids)::uuid[]) AND state = 'queued'
RETURNING id, asset_id;

-- name: RequestCancelRunning :execrows
UPDATE encoding_jobs SET cancel_requested = true
WHERE asset_id = ANY(sqlc.arg(asset_ids)::uuid[]) AND state = 'running';

-- name: ClaimJob :many
UPDATE encoding_jobs SET state = 'running', started_at = clock_timestamp(), lease_owner = sqlc.arg(owner),
    lease_token = sqlc.arg(token), lease_until = clock_timestamp() + make_interval(secs => sqlc.arg(lease_secs)::float8),
    progress = 0, eta_seconds = NULL
WHERE id = (
    SELECT q.id FROM encoding_jobs q WHERE q.state = 'queued'
    ORDER BY (q.kind = 'repack') DESC, q.created_at, q.id
    LIMIT 1 FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: RequeueExpired :many
UPDATE encoding_jobs SET
    interruptions = CASE WHEN cancel_requested THEN interruptions ELSE interruptions + 1 END,
    state = CASE WHEN cancel_requested THEN 'cancelled' WHEN interruptions + 1 >= 3 THEN 'failed' ELSE 'queued' END,
    error_code = CASE WHEN cancel_requested THEN 'cancelled' WHEN interruptions + 1 >= 3 THEN 'interrupted' ELSE NULL END,
    finished_at = CASE WHEN cancel_requested OR interruptions + 1 >= 3 THEN clock_timestamp() ELSE NULL END,
    lease_owner = NULL, lease_token = NULL, lease_until = NULL, progress = 0, eta_seconds = NULL
WHERE state = 'running' AND lease_until < clock_timestamp()
RETURNING id, asset_id, state, error_code;

-- name: RenewJob :many
UPDATE encoding_jobs SET progress = $3, eta_seconds = $4,
    lease_until = clock_timestamp() + make_interval(secs => sqlc.arg(lease_secs)::float8)
WHERE id = $1 AND lease_token = $2 AND state = 'running'
RETURNING cancel_requested;

-- name: JobAsset :many
SELECT asset_id FROM encoding_jobs WHERE id = $1 AND lease_token = $2 AND state = 'running';

-- name: HoldJob :many
SELECT id FROM encoding_jobs WHERE id = $1 AND lease_token = $2 AND state = 'running' FOR UPDATE;

-- name: FinishJob :many
UPDATE encoding_jobs SET state = sqlc.arg(state), error_code = sqlc.narg(error_code), error_detail = sqlc.narg(error_detail),
    progress = CASE WHEN sqlc.arg(state) = 'succeeded' THEN 1 ELSE progress END, eta_seconds = NULL,
    finished_at = clock_timestamp(), lease_owner = NULL, lease_token = NULL, lease_until = NULL
WHERE id = sqlc.arg(id) AND lease_token = sqlc.arg(token) AND state = 'running'
RETURNING asset_id;

-- name: ReleaseJob :many
UPDATE encoding_jobs SET
    state = CASE WHEN cancel_requested THEN 'cancelled' ELSE 'queued' END,
    error_code = CASE WHEN cancel_requested THEN 'cancelled' ELSE NULL END,
    finished_at = CASE WHEN cancel_requested THEN clock_timestamp() ELSE NULL END,
    progress = 0, eta_seconds = NULL, lease_owner = NULL, lease_token = NULL, lease_until = NULL
WHERE id = $1 AND lease_token = $2 AND state = 'running'
RETURNING asset_id, state;

-- name: LiveTokens :many
SELECT lease_token::uuid FROM encoding_jobs
WHERE state = 'running' AND lease_until > clock_timestamp() AND lease_token IS NOT NULL;

-- name: Beat :exec
INSERT INTO encoder_instances (owner, seen_at) VALUES ($1, clock_timestamp())
ON CONFLICT (owner) DO UPDATE SET seen_at = EXCLUDED.seen_at;

-- name: EncoderSeen :one
SELECT coalesce(max(seen_at), 'epoch'::timestamptz)::timestamptz FROM encoder_instances;

-- name: LatestJob :many
SELECT * FROM encoding_jobs WHERE asset_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: LockLatestJob :many
SELECT * FROM encoding_jobs WHERE asset_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1 FOR UPDATE;

-- name: CancelQueuedJob :many
UPDATE encoding_jobs SET state = 'cancelled', error_code = 'cancelled', finished_at = clock_timestamp()
WHERE id = $1 AND state = 'queued'
RETURNING id;

-- name: RequestCancelJob :exec
UPDATE encoding_jobs SET cancel_requested = true WHERE id = $1 AND state = 'running';

-- name: NextStreamSeq :one
UPDATE assets SET stream_seq = stream_seq + 1 WHERE id = $1 RETURNING stream_seq;

-- name: InsertPendingStreamDir :exec
INSERT INTO asset_stream_dirs (asset_id, dir, state, created_at) VALUES ($1, $2, 'pending', clock_timestamp());

-- name: CurrentStreamDir :many
SELECT dir FROM asset_stream_dirs WHERE asset_id = $1 AND state = 'current';

-- name: RetireCurrentStreamDir :exec
UPDATE asset_stream_dirs SET state = 'retired', retired_at = clock_timestamp()
WHERE asset_id = $1 AND state = 'current' AND dir <> $2;

-- name: PromoteStreamDir :execrows
UPDATE asset_stream_dirs SET state = 'current' WHERE asset_id = $1 AND dir = $2 AND state = 'pending';

-- name: RecordLegacyStreamDir :exec
INSERT INTO asset_stream_dirs (asset_id, dir, state) VALUES ($1, 'stream', 'current')
ON CONFLICT (asset_id, dir) DO UPDATE SET state = 'current', retired_at = NULL;

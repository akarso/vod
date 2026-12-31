-- name: GrantFreeIfFree :exec
-- Takes the free_offer right only while the title is free; a repeat (or a
-- parallel start) is a no-op.
INSERT INTO entitlements (id, account_id, title_id, source)
SELECT @id::uuid, @account_id::uuid, t.id, 'free_offer' FROM titles t
WHERE t.id = @title_id::uuid AND t.free_for_viewers
ON CONFLICT (account_id, title_id) WHERE source = 'free_offer' DO NOTHING;

-- name: Valid :one
-- A right that has not expired; a free_offer one only while the title is free.
SELECT EXISTS (
  SELECT 1 FROM entitlements e JOIN titles t ON t.id = e.title_id
  WHERE e.account_id = @account_id::uuid AND e.title_id = @title_id::uuid
    AND (e.expires_at IS NULL OR e.expires_at > @now::timestamptz)
    AND (e.source <> 'free_offer' OR t.free_for_viewers)
)::boolean;

-- name: TitleFree :one
SELECT EXISTS (SELECT 1 FROM titles WHERE id = @title_id::uuid AND free_for_viewers)::boolean;

-- name: ClaimIdempotencyKey :execrows
INSERT INTO idempotency_keys (owner, key, request_hash, created_at) VALUES (?, ?, ?, ?)
ON CONFLICT (owner, key) DO NOTHING;

-- name: GetIdempotencyKey :one
SELECT * FROM idempotency_keys WHERE owner = ? AND key = ?;

-- name: FinishIdempotencyKey :exec
UPDATE idempotency_keys SET status = ?, content_type = ?, location = ?, body = ? WHERE owner = ? AND key = ?;

-- name: DeleteIdempotencyKey :exec
DELETE FROM idempotency_keys WHERE owner = ? AND key = ?;

-- name: PruneIdempotencyKeys :exec
DELETE FROM idempotency_keys WHERE created_at < ? OR status = 0 AND created_at < sqlc.arg(stale);

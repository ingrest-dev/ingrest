-- name: CreateAPIToken :exec
INSERT INTO api_tokens (id, name, prefix, token_hash, scopes, allowed_cidrs, expires_at, grant_id, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetAPITokenByHash :one
SELECT * FROM api_tokens WHERE token_hash = ?;

-- name: GetAPIToken :one
SELECT * FROM api_tokens WHERE id = ?;

-- name: ListAPITokens :many
SELECT * FROM api_tokens WHERE grant_id IS NULL ORDER BY created_at DESC;

-- name: UpdateAPIToken :execrows
UPDATE api_tokens SET name = ?, scopes = ?, allowed_cidrs = ?, expires_at = ? WHERE id = ? AND grant_id IS NULL;

-- name: TouchAPIToken :exec
UPDATE api_tokens SET last_used_at = ?, last_used_ip = ? WHERE id = ?;

-- name: DeleteAPIToken :execrows
DELETE FROM api_tokens WHERE id = ?;

-- name: DeleteAllAPITokens :exec
DELETE FROM api_tokens;

-- name: CreateAPIToken :exec
INSERT INTO api_tokens (id, name, prefix, token_hash, scopes, allowed_cidrs, blocked_sources, expires_at, grant_id, app, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetAPITokenByHash :one
SELECT * FROM api_tokens WHERE token_hash = ?;

-- name: GetAPIToken :one
SELECT * FROM api_tokens WHERE id = ?;

-- name: ListAPITokens :many
SELECT * FROM api_tokens WHERE grant_id IS NULL ORDER BY created_at DESC;

-- name: UpdateAPIToken :execrows
UPDATE api_tokens SET name = ?, scopes = ?, allowed_cidrs = ?, blocked_sources = ?, expires_at = ? WHERE id = ? AND grant_id IS NULL;

-- name: SetGrantTokenSources :exec
UPDATE api_tokens SET allowed_cidrs = sqlc.arg(allowed_cidrs), blocked_sources = sqlc.arg(blocked_sources) WHERE grant_id = sqlc.arg(grant_id);

-- name: TouchAPIToken :exec
UPDATE api_tokens SET last_used_at = ?, last_used_ip = ? WHERE id = ?;

-- name: DeleteAPIToken :execrows
DELETE FROM api_tokens WHERE id = ?;

-- name: DeleteAllAPITokens :exec
DELETE FROM api_tokens;

-- name: SyncGrantTokenSources :exec
UPDATE api_tokens SET
  allowed_cidrs = (SELECT g.sources FROM oauth_grants g WHERE g.id = api_tokens.grant_id),
  blocked_sources = (SELECT g.blocked_sources FROM oauth_grants g WHERE g.id = api_tokens.grant_id)
WHERE api_tokens.id = sqlc.arg(id) AND api_tokens.grant_id IS NOT NULL;

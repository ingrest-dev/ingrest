-- name: CreateOAuthClient :exec
INSERT INTO oauth_clients (id, name, redirect_uris, created_at) VALUES (?, ?, ?, ?);

-- name: GetOAuthClient :one
SELECT * FROM oauth_clients WHERE id = ?;

-- name: CountOAuthClients :one
SELECT count(*) FROM oauth_clients;

-- name: PruneOAuthClients :exec
DELETE FROM oauth_clients WHERE oauth_clients.created_at < sqlc.arg(before) AND NOT EXISTS (SELECT 1 FROM oauth_grants g WHERE g.client_id = oauth_clients.id);

-- name: CreateOAuthGrant :exec
INSERT INTO oauth_grants (id, client_id, actor, scopes, refresh_hash, created_at, refreshed_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetOAuthGrantByRefresh :one
SELECT * FROM oauth_grants WHERE refresh_hash = ?;

-- name: RotateOAuthGrant :execrows
UPDATE oauth_grants SET refresh_hash = sqlc.arg(refresh_hash), prev_refresh_hash = sqlc.arg(old_hash), token_id = sqlc.arg(token_id),
    refreshed_at = sqlc.arg(refreshed_at), expires_at = sqlc.arg(expires_at)
WHERE id = sqlc.arg(id) AND refresh_hash = sqlc.arg(old_hash);

-- name: ListOAuthGrants :many
SELECT g.*, c.name AS client_name FROM oauth_grants g JOIN oauth_clients c ON c.id = g.client_id ORDER BY g.created_at DESC;

-- name: GetOAuthGrant :one
SELECT * FROM oauth_grants WHERE id = ?;

-- name: DeleteOAuthGrant :execrows
DELETE FROM oauth_grants WHERE id = ?;

-- name: PruneOAuthGrants :many
DELETE FROM oauth_grants WHERE expires_at < ? RETURNING id;

-- name: PruneOAuthTokens :exec
DELETE FROM api_tokens WHERE grant_id IS NOT NULL AND expires_at < ?;

-- name: SetOAuthGrantToken :exec
UPDATE oauth_grants SET token_id = ? WHERE id = ?;

-- name: DeleteAllOAuthGrants :exec
DELETE FROM oauth_grants;

-- name: GetOAuthGrantByPrevRefresh :one
SELECT * FROM oauth_grants WHERE prev_refresh_hash = ? AND prev_refresh_hash != '';

-- name: PruneUnusedOAuthClients :exec
DELETE FROM oauth_clients WHERE id IN (
    SELECT c.id FROM oauth_clients c
    WHERE c.created_at < sqlc.arg(before) AND NOT EXISTS (SELECT 1 FROM oauth_grants g WHERE g.client_id = c.id)
    ORDER BY c.created_at LIMIT sqlc.arg(n)
);

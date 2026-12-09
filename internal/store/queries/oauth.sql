-- name: CreateOAuthClient :exec
INSERT INTO oauth_clients (id, name, redirect_uris, created_at) VALUES (?, ?, ?, ?);

-- name: GetOAuthClient :one
SELECT * FROM oauth_clients WHERE id = ?;

-- name: CountOAuthClients :one
SELECT count(*) FROM oauth_clients WHERE id NOT LIKE 'scan-%';

-- name: TrimScanOAuthClients :exec
DELETE FROM oauth_clients WHERE id LIKE 'scan-%'
    AND NOT EXISTS (SELECT 1 FROM oauth_grants g WHERE g.client_id = oauth_clients.id)
    AND id NOT IN (SELECT id FROM oauth_clients WHERE id LIKE 'scan-%' ORDER BY created_at DESC, id DESC LIMIT sqlc.arg(keep));

-- name: PruneOAuthClients :exec
DELETE FROM oauth_clients WHERE oauth_clients.created_at < sqlc.arg(before) AND NOT EXISTS (SELECT 1 FROM oauth_grants g WHERE g.client_id = oauth_clients.id);

-- name: CreateOAuthGrant :exec
INSERT INTO oauth_grants (id, client_id, actor, scopes, refresh_hash, created_at, refreshed_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: RefreshOAuthGrant :execrows
UPDATE oauth_grants SET refresh_hash = sqlc.arg(refresh_hash), token_id = sqlc.arg(token_id),
    refreshed_at = sqlc.arg(refreshed_at), expires_at = sqlc.arg(expires_at)
WHERE id = sqlc.arg(id);

-- name: UpdateOAuthGrantSources :execrows
UPDATE oauth_grants SET sources = sqlc.arg(sources), blocked_sources = sqlc.arg(blocked_sources) WHERE id = sqlc.arg(id);

-- name: InsertOAuthRefresh :exec
INSERT INTO oauth_refresh_tokens (hash, grant_id, created_at) VALUES (?, ?, ?);

-- name: GetOAuthRefresh :one
SELECT * FROM oauth_refresh_tokens WHERE hash = ?;

-- name: UseOAuthRefresh :exec
UPDATE oauth_refresh_tokens SET used_at = sqlc.arg(used_at) WHERE hash = sqlc.arg(hash) AND used_at IS NULL;

-- name: TrimOAuthRefresh :exec
DELETE FROM oauth_refresh_tokens WHERE oauth_refresh_tokens.grant_id = sqlc.arg(grant_id) AND oauth_refresh_tokens.hash NOT IN (
    SELECT r.hash FROM oauth_refresh_tokens r WHERE r.grant_id = sqlc.arg(grant_id) ORDER BY r.created_at DESC LIMIT sqlc.arg(keep)
);

-- name: PruneOAuthRefresh :exec
DELETE FROM oauth_refresh_tokens WHERE used_at < sqlc.arg(before);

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

-- name: PruneUnusedOAuthClients :exec
DELETE FROM oauth_clients WHERE id IN (
    SELECT c.id FROM oauth_clients c
    WHERE c.created_at < sqlc.arg(before) AND c.id NOT LIKE 'scan-%' AND NOT EXISTS (SELECT 1 FROM oauth_grants g WHERE g.client_id = c.id)
    ORDER BY c.created_at LIMIT sqlc.arg(n)
);

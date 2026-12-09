-- name: GetEdgeBan :one
SELECT * FROM edge_bans WHERE node_id = ? AND scope = ? AND cidr = ?;

-- name: GetEdgeBanByID :one
SELECT * FROM edge_bans WHERE node_id = ? AND id = ?;

-- name: SaveEdgeBan :exec
INSERT INTO edge_bans (id, node_id, scope, cidr, reason, count, last_at, expires_at, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (node_id, scope, cidr) DO UPDATE SET
    reason = excluded.reason,
    count = excluded.count,
    last_at = excluded.last_at,
    expires_at = excluded.expires_at;

-- name: ListActiveEdgeBans :many
SELECT * FROM edge_bans WHERE node_id = ? AND expires_at > ? ORDER BY last_at DESC;

-- name: CountActiveEdgeBans :one
SELECT COUNT(*) FROM edge_bans WHERE node_id = ? AND expires_at > ?;

-- name: ExpireEdgeBan :execrows
UPDATE edge_bans SET expires_at = ? WHERE node_id = ? AND id = ? AND expires_at > ?;

-- name: ListEdgeBansExpiredSince :many
SELECT * FROM edge_bans WHERE node_id = ? AND expires_at > ? AND expires_at <= ?;

-- name: PurgeEdgeBans :exec
DELETE FROM edge_bans WHERE last_at < ? AND expires_at < ?;

-- name: FirstExpiringEdgeBan :one
SELECT * FROM edge_bans WHERE node_id = ? AND expires_at > ? ORDER BY expires_at, last_at LIMIT 1;

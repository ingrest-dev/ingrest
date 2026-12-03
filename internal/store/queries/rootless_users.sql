-- name: ListRootlessUsers :many
SELECT * FROM rootless_users WHERE node_id = ? ORDER BY username;

-- name: GetRootlessUser :one
SELECT * FROM rootless_users WHERE id = ?;

-- name: GetRootlessUserByName :one
SELECT * FROM rootless_users WHERE node_id = ? AND username = ?;

-- name: InsertRootlessUser :exec
INSERT INTO rootless_users (id, node_id, username, uid, created, created_at) VALUES (?, ?, ?, ?, ?, ?);

-- name: DeleteRootlessUser :exec
DELETE FROM rootless_users WHERE id = ?;

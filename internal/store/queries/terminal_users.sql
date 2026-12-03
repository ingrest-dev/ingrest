-- name: ListTerminalUsers :many
SELECT * FROM terminal_users WHERE node_id = ? ORDER BY username;

-- name: GetTerminalUser :one
SELECT * FROM terminal_users WHERE node_id = ? AND id = ?;

-- name: InsertTerminalUser :exec
INSERT INTO terminal_users (id, node_id, username, uid, shell, sudo, created, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateTerminalUserState :exec
UPDATE terminal_users SET shell = ?, sudo = ? WHERE node_id = ? AND id = ?;

-- name: DeleteTerminalUser :exec
DELETE FROM terminal_users WHERE node_id = ? AND id = ?;

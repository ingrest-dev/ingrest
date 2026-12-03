-- name: ListProcesses :many
SELECT * FROM processes WHERE node_id = ? ORDER BY name;

-- name: GetProcess :one
SELECT * FROM processes WHERE id = ?;

-- name: InsertProcess :exec
INSERT INTO processes (id, node_id, name, spec, env, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: UpdateProcess :exec
UPDATE processes SET spec = ?, env = ?, updated_at = ? WHERE id = ?;

-- name: DeleteProcess :exec
DELETE FROM processes WHERE id = ?;

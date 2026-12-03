-- name: ListRegistries :many
SELECT * FROM registries ORDER BY name;

-- name: GetRegistry :one
SELECT * FROM registries WHERE id = ?;

-- name: CreateRegistry :exec
INSERT INTO registries (id, node_id, name, host, username, password, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateRegistry :execrows
UPDATE registries SET name = ?, host = ?, username = ?, password = ?, updated_at = ? WHERE id = ?;

-- name: DeleteRegistry :execrows
DELETE FROM registries WHERE id = ?;

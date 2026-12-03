-- name: GetPgPooler :one
SELECT * FROM pg_poolers WHERE instance_id = ?;

-- name: ListPgPoolers :many
SELECT * FROM pg_poolers;

-- name: InsertPgPooler :exec
INSERT INTO pg_poolers (instance_id, port, image, password, settings, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: UpdatePgPooler :exec
UPDATE pg_poolers SET port = ?, image = ?, settings = ?, updated_at = ? WHERE instance_id = ?;

-- name: DeletePgPooler :exec
DELETE FROM pg_poolers WHERE instance_id = ?;

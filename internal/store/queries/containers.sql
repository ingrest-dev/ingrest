-- name: GetContainerSpec :one
SELECT * FROM container_specs WHERE id = ?;

-- name: FindContainerSpec :one
SELECT * FROM container_specs WHERE node_id = ? AND runtime = ? AND name = ?;

-- name: UpsertContainerSpec :exec
INSERT INTO container_specs (id, node_id, runtime, name, spec, secrets, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    runtime = excluded.runtime,
    name = excluded.name,
    spec = excluded.spec,
    secrets = excluded.secrets,
    updated_at = excluded.updated_at;

-- name: DeleteContainerSpec :exec
DELETE FROM container_specs WHERE id = ?;

-- name: DeleteContainerSpecByName :exec
DELETE FROM container_specs WHERE node_id = ? AND runtime = ? AND name = ?;

-- name: InsertContainerSwap :exec
INSERT INTO container_swaps (id, node_id, runtime, name, new_name, old_id, was_running, phase, spec_id, spec, secrets, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListContainerSwaps :many
SELECT * FROM container_swaps WHERE node_id = ? ORDER BY created_at;

-- name: SetContainerSwapPhase :exec
UPDATE container_swaps SET phase = ? WHERE id = ?;

-- name: DeleteContainerSwap :exec
DELETE FROM container_swaps WHERE id = ?;

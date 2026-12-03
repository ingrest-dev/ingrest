-- name: ListAgentControllers :many
SELECT * FROM agent_controllers ORDER BY created_at;

-- name: GetAgentControllerByFingerprint :one
SELECT * FROM agent_controllers WHERE fingerprint = ?;

-- name: InsertAgentController :exec
INSERT INTO agent_controllers (id, name, fingerprint, address, created_at) VALUES (?, ?, ?, ?, ?);

-- name: DeleteAgentController :exec
DELETE FROM agent_controllers WHERE id = ?;

-- name: DeleteAgentControllerByFingerprint :exec
DELETE FROM agent_controllers WHERE fingerprint = ?;

-- name: TouchAgentController :exec
UPDATE agent_controllers SET last_seen = ? WHERE id = ?;

-- name: InsertAgentJoinCode :exec
INSERT INTO agent_join_codes (secret_hash, expires_at, node_name, node_id) VALUES (?, ?, ?, ?);

-- name: TakeAgentJoinCode :one
DELETE FROM agent_join_codes WHERE secret_hash = ? AND expires_at > ? RETURNING node_name, node_id;

-- name: PruneAgentJoinCodes :exec
DELETE FROM agent_join_codes WHERE expires_at <= ?;

-- name: DeleteAgentJoinCodes :exec
DELETE FROM agent_join_codes;

-- name: RecordCrash :one
INSERT INTO crashes (id, node_id, kind, source, message, stack, signature, version, count, created_at, last_seen)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
ON CONFLICT (node_id, signature) DO UPDATE SET
    count = crashes.count + 1, last_seen = excluded.last_seen, message = excluded.message,
    stack = excluded.stack, version = excluded.version, source = excluded.source
RETURNING *;

-- name: ListCrashes :many
SELECT * FROM crashes WHERE node_id = ? ORDER BY last_seen DESC LIMIT ?;

-- name: GetCrash :one
SELECT * FROM crashes WHERE node_id = ? AND id = ?;

-- name: DeleteCrash :execrows
DELETE FROM crashes WHERE node_id = ? AND id = ?;

-- name: DeleteCrashes :execrows
DELETE FROM crashes WHERE node_id = ?;

-- name: PruneCrashes :exec
DELETE FROM crashes WHERE crashes.node_id = sqlc.arg(node_id) AND crashes.kind <> 'ui' AND crashes.id NOT IN (
    SELECT c.id FROM crashes c WHERE c.node_id = sqlc.arg(node_id) AND c.kind <> 'ui' ORDER BY c.last_seen DESC LIMIT sqlc.arg(keep)
);

-- name: PruneUICrashes :exec
DELETE FROM crashes WHERE crashes.node_id = sqlc.arg(node_id) AND crashes.kind = 'ui' AND crashes.id NOT IN (
    SELECT c.id FROM crashes c WHERE c.node_id = sqlc.arg(node_id) AND c.kind = 'ui' ORDER BY c.last_seen DESC LIMIT sqlc.arg(keep)
);

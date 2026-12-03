-- name: InsertUpdateHistory :execrows
INSERT INTO update_history (id, node_id, kind, object, from_version, to_version, actor, result, error, job_id, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT DO NOTHING;

-- name: ListUpdateHistory :many
SELECT * FROM update_history
WHERE node_id = sqlc.arg(node_id)
  AND (created_at < sqlc.arg(before) OR (created_at = sqlc.arg(before) AND id < CAST(sqlc.arg(before_id) AS TEXT)))
  AND (CAST(sqlc.arg(kind) AS TEXT) = '' OR kind = sqlc.arg(kind))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(max_rows);

-- name: LastUpdateHistory :one
SELECT * FROM update_history
WHERE node_id = ? AND kind = ? AND object = ?
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: PruneUpdateHistory :exec
DELETE FROM update_history WHERE update_history.node_id = sqlc.arg(node_id) AND update_history.id NOT IN (
    SELECT h.id FROM update_history h WHERE h.node_id = sqlc.arg(node_id) ORDER BY h.created_at DESC, h.id DESC LIMIT sqlc.arg(keep)
);

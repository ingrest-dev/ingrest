-- name: ListNodes :many
SELECT * FROM nodes ORDER BY name;

-- name: GetNode :one
SELECT * FROM nodes WHERE id = ?;

-- name: InsertNode :exec
INSERT INTO nodes (id, name, address, fingerprint, created_at) VALUES (?, ?, ?, ?, ?);

-- name: DeleteNode :exec
DELETE FROM nodes WHERE id = ? AND id != 'local';

-- name: RenameNode :exec
UPDATE nodes SET name = ? WHERE id = ?;

-- name: TouchNode :exec
UPDATE nodes SET last_seen = ? WHERE id = ?;

-- name: GetNodeByFingerprint :one
SELECT * FROM nodes WHERE fingerprint = ? AND id != 'local';

-- name: SetNodeFingerprint :execrows
UPDATE nodes SET fingerprint = ? WHERE id = ? AND id != 'local';

-- name: SeeNode :exec
UPDATE nodes SET last_seen = ?, address = ? WHERE id = ?;

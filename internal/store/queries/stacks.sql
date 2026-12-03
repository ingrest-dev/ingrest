-- name: ListStacks :many
SELECT * FROM stacks WHERE node_id = ? ORDER BY name;

-- name: GetStack :one
SELECT * FROM stacks WHERE id = ?;

-- name: InsertStack :exec
INSERT INTO stacks (id, node_id, name, project, runtime, dir, files, env_files, profiles, source, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: SetStackSetup :exec
UPDATE stacks SET files = ?, env_files = ?, profiles = ?, updated_at = ? WHERE id = ?;

-- name: TouchStack :exec
UPDATE stacks SET updated_at = ? WHERE id = ?;

-- name: DeleteStack :exec
DELETE FROM stacks WHERE id = ?;

-- name: InsertStackVersion :exec
INSERT INTO stack_versions (id, stack_id, actor, note, status, created_at)
VALUES (?, ?, ?, ?, ?, ?);

-- name: InsertStackVersionFile :exec
INSERT INTO stack_version_files (version_id, position, path, kind, content, sealed)
VALUES (?, ?, ?, ?, ?, ?);

-- name: ListStackVersionFiles :many
SELECT * FROM stack_version_files WHERE version_id = ? ORDER BY position;

-- name: SetStackVersionStatus :exec
UPDATE stack_versions SET status = ? WHERE id = ?;

-- name: ListStackVersions :many
SELECT id, stack_id, actor, note, status, created_at FROM stack_versions WHERE stack_id = ? ORDER BY created_at DESC, id DESC LIMIT ?;

-- name: GetStackVersion :one
SELECT * FROM stack_versions WHERE id = ? AND stack_id = ?;

-- name: DeleteStackVersions :exec
DELETE FROM stack_versions WHERE stack_id = ?;

-- name: PruneStackVersions :exec
DELETE FROM stack_versions WHERE stack_versions.stack_id = sqlc.arg(stack_id) AND stack_versions.id NOT IN (
    SELECT v.id FROM stack_versions v WHERE v.stack_id = sqlc.arg(stack_id) ORDER BY v.created_at DESC, v.id DESC LIMIT sqlc.arg(keep)
);

-- name: DeleteStackVersion :exec
DELETE FROM stack_versions WHERE id = ? AND stack_id = ?;

-- name: SetStackProject :exec
UPDATE stacks SET project = ?, updated_at = ? WHERE id = ?;

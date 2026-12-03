-- name: GetPgPitr :one
SELECT * FROM pg_pitr WHERE instance_id = ?;

-- name: ListPgPitr :many
SELECT p.* FROM pg_pitr p JOIN pg_instances i ON i.id = p.instance_id WHERE i.node_id = ? ORDER BY i.name;

-- name: UpsertPgPitr :exec
INSERT INTO pg_pitr (instance_id, storage_id, enabled, schedule, keep_full, compression, archive_timeout, key, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (instance_id) DO UPDATE SET storage_id = excluded.storage_id, enabled = excluded.enabled, schedule = excluded.schedule,
    keep_full = excluded.keep_full, compression = excluded.compression, archive_timeout = excluded.archive_timeout, updated_at = excluded.updated_at;

-- name: SetPgPitrBackup :exec
UPDATE pg_pitr SET last_backup_at = ?, last_error = ? WHERE instance_id = ?;

-- name: SetPgPitrError :exec
UPDATE pg_pitr SET last_error = ? WHERE instance_id = ?;

-- name: SetPgPitrPrevious :exec
UPDATE pg_pitr SET previous = ? WHERE instance_id = ?;

-- name: CountPgPitrByStorage :one
SELECT count(*) FROM pg_pitr WHERE storage_id = sqlc.arg(storage_id) OR applied_storage = sqlc.arg(storage_id);

-- name: SetPgPitrApplied :exec
UPDATE pg_pitr SET applied_enabled = ?, applied_storage = ? WHERE instance_id = ?;

-- name: TouchPgPitr :exec
UPDATE pg_pitr SET updated_at = ? WHERE instance_id = ?;

-- name: SetPgPitrAbandoned :exec
UPDATE pg_pitr SET abandoned = ? WHERE instance_id = ?;

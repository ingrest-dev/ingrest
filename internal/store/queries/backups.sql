-- name: ListBackupStorages :many
SELECT * FROM backup_storages WHERE node_id = ? ORDER BY name;

-- name: GetBackupStorage :one
SELECT * FROM backup_storages WHERE id = ?;

-- name: InsertBackupStorage :exec
INSERT INTO backup_storages (id, node_id, name, kind, config, secret, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateBackupStorage :exec
UPDATE backup_storages SET name = ?, config = ?, secret = ?, updated_at = ? WHERE id = ?;

-- name: SetBackupStorageCheck :exec
UPDATE backup_storages SET checked_at = ?, check_error = ? WHERE id = ?;

-- name: SetBackupStorageStatus :exec
UPDATE backup_storages SET status = ? WHERE id = ?;

-- name: SetBackupStorageState :exec
UPDATE backup_storages SET state = ? WHERE id = ?;

-- name: DeleteBackupStorage :exec
DELETE FROM backup_storages WHERE id = ?;

-- name: ListBackupSets :many
SELECT * FROM backup_sets WHERE node_id = ? ORDER BY name;

-- name: GetBackupSet :one
SELECT * FROM backup_sets WHERE id = ?;

-- name: InsertBackupSet :exec
INSERT INTO backup_sets (id, node_id, name, spec, password, enabled, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateBackupSet :exec
UPDATE backup_sets SET name = ?, spec = ?, enabled = ?, updated_at = ? WHERE id = ?;

-- name: SetBackupSetEnabled :exec
UPDATE backup_sets SET enabled = ?, updated_at = ? WHERE id = ?;

-- name: DeleteBackupSet :exec
DELETE FROM backup_sets WHERE id = ?;

-- name: ListBackupRepos :many
SELECT * FROM backup_repos;

-- name: ListBackupReposBySet :many
SELECT * FROM backup_repos WHERE set_id = ?;

-- name: GetBackupRepo :one
SELECT * FROM backup_repos WHERE set_id = ? AND storage_id = ?;

-- name: InsertBackupRepo :exec
INSERT INTO backup_repos (set_id, storage_id, initialized_at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING;

-- name: AddBackupRepoSnapshot :exec
UPDATE backup_repos SET snapshots = snapshots + 1 WHERE set_id = ? AND storage_id = ?;

-- name: SetBackupRepoStats :exec
UPDATE backup_repos SET snapshots = ?, size = ?, raw_size = ? WHERE set_id = ? AND storage_id = ?;

-- name: SetBackupRepoCheck :exec
UPDATE backup_repos SET checked_at = ?, check_error = ? WHERE set_id = ? AND storage_id = ?;

-- name: SetBackupRepoVerified :exec
UPDATE backup_repos SET verified_snapshot = ?, verified_at = ? WHERE set_id = ? AND storage_id = ?;

-- name: DeleteBackupRepo :exec
DELETE FROM backup_repos WHERE set_id = ? AND storage_id = ?;

-- name: InsertBackupRun :exec
INSERT INTO backup_runs (id, set_id, kind, trigger, actor, status, job_id, started_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: SetBackupRunJob :exec
UPDATE backup_runs SET job_id = ? WHERE id = ?;

-- name: FinishBackupRun :exec
UPDATE backup_runs SET status = ?, snapshot = ?, added = ?, total = ?, files = ?, warnings = ?, error = ?, reason = ?, finished_at = ?, duration_ms = ? WHERE id = ?;

-- name: SetBackupRunDetails :exec
UPDATE backup_runs SET details = ? WHERE id = ?;

-- name: GetBackupRun :one
SELECT * FROM backup_runs WHERE id = ?;

-- name: ListBackupRuns :many
SELECT * FROM backup_runs WHERE set_id = ? ORDER BY id DESC LIMIT ?;

-- name: LastBackupRun :one
SELECT * FROM backup_runs WHERE set_id = ? AND kind = 'backup' ORDER BY id DESC LIMIT 1;

-- name: LastBackupRunOfKind :one
SELECT * FROM backup_runs WHERE set_id = ? AND kind = ? AND status != 'running' ORDER BY id DESC LIMIT 1;

-- name: LastConnectedBackupRun :one
SELECT * FROM backup_runs WHERE set_id = ? AND kind = ? AND status != 'running' AND reason != 'device_offline' ORDER BY id DESC LIMIT 1;

-- name: PruneBackupRuns :exec
DELETE FROM backup_runs WHERE backup_runs.set_id = sqlc.arg(set_id) AND backup_runs.id NOT IN (SELECT r.id FROM backup_runs r WHERE r.set_id = sqlc.arg(set_id) ORDER BY r.id DESC LIMIT sqlc.arg(keep));

-- name: ActiveBackupRuns :many
SELECT * FROM backup_runs WHERE status = 'running' ORDER BY id;

-- name: MarkRestoredBackupRuns :exec
UPDATE backup_runs SET status = 'succeeded', snapshot = ?, error = '', finished_at = ? WHERE set_id = ? AND kind = 'backup' AND status = 'running';

-- name: LastSucceededBackupRun :one
SELECT * FROM backup_runs WHERE set_id = ? AND kind = 'backup' AND status = 'succeeded' ORDER BY id DESC LIMIT 1;

-- name: LastStoredBackupRun :one
SELECT * FROM backup_runs WHERE set_id = ? AND kind = 'backup' AND status IN ('succeeded', 'partial') ORDER BY id DESC LIMIT 1;

-- name: LastAnsweredBackupRun :one
SELECT * FROM backup_runs WHERE set_id = ? AND kind = 'backup' AND (status IN ('succeeded', 'partial') OR reason = 'canceled') ORDER BY id DESC LIMIT 1;

-- name: CountFailedBackupRuns :one
SELECT count(*) FROM backup_runs WHERE set_id = ? AND kind = 'backup' AND status = 'failed' AND reason != 'device_offline' AND id > ?;

-- name: ListBackupStoragesOfKind :many
SELECT * FROM backup_storages WHERE node_id = ? AND kind = ? ORDER BY name;

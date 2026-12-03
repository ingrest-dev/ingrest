-- name: ListPgInstances :many
SELECT * FROM pg_instances WHERE node_id = ? ORDER BY name;

-- name: GetPgInstance :one
SELECT * FROM pg_instances WHERE id = ?;

-- name: InsertPgInstance :exec
INSERT INTO pg_instances (id, node_id, name, kind, major, image, runtime, host, port, username, password, sslmode, dbname, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdatePgInstance :exec
UPDATE pg_instances SET name = ?, major = ?, image = ?, host = ?, port = ?, username = ?, password = ?, sslmode = ?, dbname = ?, updated_at = ? WHERE id = ?;

-- name: SetPgVersion :exec
UPDATE pg_instances SET major = ?, image = ?, updated_at = ? WHERE id = ?;

-- name: SetPgPassword :exec
UPDATE pg_instances SET password = ?, updated_at = ? WHERE id = ?;

-- name: DeletePgInstance :exec
DELETE FROM pg_instances WHERE id = ?;

-- name: ListPgSecrets :many
SELECT * FROM pg_secrets WHERE instance_id = ?;

-- name: GetPgSecret :one
SELECT * FROM pg_secrets WHERE instance_id = ? AND role = ?;

-- name: UpsertPgSecret :exec
INSERT INTO pg_secrets (instance_id, role, password, rotated_at) VALUES (?, ?, ?, ?)
ON CONFLICT (instance_id, role) DO UPDATE SET password = excluded.password, rotated_at = excluded.rotated_at;

-- name: DeletePgSecret :exec
DELETE FROM pg_secrets WHERE instance_id = ? AND role = ?;

-- name: ListPgDumps :many
SELECT * FROM pg_dumps WHERE instance_id = ? ORDER BY id DESC LIMIT ?;

-- name: GetPgDump :one
SELECT * FROM pg_dumps WHERE id = ?;

-- name: InsertPgDump :exec
INSERT INTO pg_dumps (id, instance_id, database, format, file, status, reason, job_id, actor, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: FinishPgDump :exec
UPDATE pg_dumps SET status = ?, size = ?, finished_at = ? WHERE id = ?;

-- name: SetPgDumpJob :exec
UPDATE pg_dumps SET job_id = ? WHERE id = ?;

-- name: DeletePgDump :exec
DELETE FROM pg_dumps WHERE id = ?;

-- name: FailRunningPgDumps :exec
UPDATE pg_dumps SET status = 'failed', finished_at = ? WHERE status = 'running';

-- name: ExpiredPgDumps :many
SELECT * FROM pg_dumps WHERE reason IN ('drop', 'restore') AND created_at < ?;

-- name: SetPgPrevious :exec
UPDATE pg_instances SET prev_major = ?, prev_image = ?, prev_volume = ?, prev_at = ?, updated_at = ? WHERE id = ?;

-- name: SetPgIntent :exec
UPDATE pg_instances SET intent = ? WHERE id = ?;

-- name: ListPgIntents :many
SELECT * FROM pg_instances WHERE node_id = ? AND intent <> '' ORDER BY name;

-- name: RunningPgDumps :many
SELECT * FROM pg_dumps WHERE status = 'running';

-- name: GetPgReplEndpoint :one
SELECT * FROM pg_repl_endpoints WHERE instance_id = ?;

-- name: ListPgReplEndpoints :many
SELECT e.*, i.name AS instance_name FROM pg_repl_endpoints e JOIN pg_instances i ON i.id = e.instance_id WHERE i.node_id = ? ORDER BY e.port;

-- name: InsertPgReplEndpoint :exec
INSERT INTO pg_repl_endpoints (instance_id, advertise, port, slot_keep_mb, ca_cert, ca_key, server_cert, server_key, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdatePgReplEndpoint :exec
UPDATE pg_repl_endpoints SET advertise = ?, slot_keep_mb = ?, server_cert = ?, server_key = ?, removing = 0, updated_at = ? WHERE instance_id = ?;

-- name: SetPgReplEndpointRemoving :exec
UPDATE pg_repl_endpoints SET removing = 1, updated_at = ? WHERE instance_id = ?;

-- name: DeletePgReplEndpoint :exec
DELETE FROM pg_repl_endpoints WHERE instance_id = ?;

-- name: ListPgReplicas :many
SELECT * FROM pg_replicas WHERE instance_id = ? ORDER BY created_at;

-- name: ListNodePgReplicas :many
SELECT r.* FROM pg_replicas r JOIN pg_instances i ON i.id = r.instance_id WHERE i.node_id = ?;

-- name: GetPgReplica :one
SELECT * FROM pg_replicas WHERE instance_id = ? AND id = ?;

-- name: InsertPgReplica :exec
INSERT INTO pg_replicas (id, instance_id, replica_instance, label, role, sources, cert_fp, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: DeletePgReplica :exec
DELETE FROM pg_replicas WHERE instance_id = ? AND id = ?;

-- name: GetPgStandby :one
SELECT * FROM pg_standbys WHERE instance_id = ?;

-- name: ListPgStandbys :many
SELECT s.* FROM pg_standbys s JOIN pg_instances i ON i.id = s.instance_id WHERE i.node_id = ?;

-- name: InsertPgStandby :exec
INSERT INTO pg_standbys (instance_id, primary_instance, primary_label, host, port, role, client_key, state, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: SeedPgStandby :exec
UPDATE pg_standbys SET host = ?, port = ?, ca_cert = ?, client_cert = ?, params = ?, state = ?, error = '', updated_at = ? WHERE instance_id = ?;

-- name: SetPgStandbyState :exec
UPDATE pg_standbys SET state = ?, error = ?, updated_at = ? WHERE instance_id = ?;

-- name: PromotePgStandby :exec
UPDATE pg_standbys SET state = 'promoted', error = '', promoted_at = ?, updated_at = ? WHERE instance_id = ?;

-- name: SetPgLogin :exec
UPDATE pg_instances SET username = ?, password = ?, dbname = ?, updated_at = ? WHERE id = ?;

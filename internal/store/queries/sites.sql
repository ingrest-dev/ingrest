-- name: ListSites :many
SELECT * FROM sites WHERE node_id = ? ORDER BY name;

-- name: GetSite :one
SELECT * FROM sites WHERE id = ?;

-- name: InsertSite :exec
INSERT INTO sites (id, node_id, name, type, enabled, spec, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateSite :execrows
UPDATE sites SET type = ?, enabled = ?, spec = ?, updated_at = ? WHERE id = ?;

-- name: DeleteSite :execrows
DELETE FROM sites WHERE id = ?;

-- name: DeleteNodeSites :exec
DELETE FROM sites WHERE node_id = ?;

-- name: InsertConfigVersion :exec
INSERT INTO config_versions (id, node_id, created_at, actor, message, status, hash, diff, files, snapshot)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: SetConfigVersionStatus :exec
UPDATE config_versions SET status = ? WHERE id = ?;

-- name: SetConfigVersionSnapshot :exec
UPDATE config_versions SET snapshot = ? WHERE id = ?;

-- name: GetConfigVersion :one
SELECT * FROM config_versions WHERE id = ?;

-- name: ListConfigVersions :many
SELECT id, node_id, created_at, actor, message, status, hash FROM config_versions
WHERE node_id = sqlc.arg(node_id) AND id < sqlc.arg(before)
ORDER BY id DESC
LIMIT sqlc.arg(max_rows);

-- name: PruneConfigVersions :exec
DELETE FROM config_versions WHERE config_versions.node_id = sqlc.arg(node_id) AND config_versions.id != sqlc.arg(current) AND config_versions.id NOT IN (
    SELECT v.id FROM config_versions v WHERE v.node_id = sqlc.arg(node_id) ORDER BY v.id DESC LIMIT sqlc.arg(keep)
);

-- name: ListLegacyConfigVersions :many
SELECT id, files FROM config_versions WHERE node_id = sqlc.arg(node_id) AND files LIKE sqlc.arg(pattern);

-- name: SetConfigVersionFiles :exec
UPDATE config_versions SET files = ?, hash = ? WHERE id = ?;

-- name: ListSiteFiles :many
SELECT f.* FROM site_files f JOIN sites s ON s.id = f.site_id WHERE s.node_id = ?;

-- name: UpsertSiteFile :exec
INSERT INTO site_files (site_id, conf, base, gen, gen_from) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (site_id) DO UPDATE SET conf = excluded.conf, base = excluded.base, gen = excluded.gen, gen_from = excluded.gen_from;

-- name: ListLibraryCatalogs :many
SELECT * FROM library_catalogs WHERE node_id = ? ORDER BY name;

-- name: GetLibraryCatalog :one
SELECT * FROM library_catalogs WHERE id = ?;

-- name: InsertLibraryCatalog :exec
INSERT INTO library_catalogs (id, node_id, name, url, branch, public_key, created_at) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: UpdateLibraryCatalog :exec
UPDATE library_catalogs SET name = ?, url = ?, branch = ?, public_key = ? WHERE id = ?;

-- name: SetLibraryCatalogSync :exec
UPDATE library_catalogs SET commit_sha = ?, synced_at = ?, error = ? WHERE id = ?;

-- name: DeleteLibraryCatalog :exec
DELETE FROM library_catalogs WHERE id = ?;

-- name: ListLibraryApps :many
SELECT * FROM library_apps ORDER BY catalog_id, slug;

-- name: GetLibraryApp :one
SELECT * FROM library_apps WHERE catalog_id = ? AND slug = ?;

-- name: UpsertLibraryApp :exec
INSERT INTO library_apps (catalog_id, slug, version, manifest, updated_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (catalog_id, slug) DO UPDATE SET version = excluded.version, manifest = excluded.manifest, updated_at = excluded.updated_at;

-- name: DeleteLibraryApp :exec
DELETE FROM library_apps WHERE catalog_id = ? AND slug = ?;

-- name: DeleteLibraryCatalogApps :exec
DELETE FROM library_apps WHERE catalog_id = ?;

-- name: ListLibraryInstalls :many
SELECT * FROM library_installs WHERE node_id = ? ORDER BY name;

-- name: GetLibraryInstall :one
SELECT * FROM library_installs WHERE id = ?;

-- name: InsertLibraryInstall :exec
INSERT INTO library_installs (id, node_id, name, catalog_id, slug, version, manifest, params, domain, port, runtime, pg_instance, pg_pooled, status, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: SetLibraryInstallStatus :exec
UPDATE library_installs SET status = ?, error = ?, updated_at = ? WHERE id = ?;

-- name: SetLibraryInstallJob :exec
UPDATE library_installs SET job_id = ?, updated_at = ? WHERE id = ?;

-- name: SetLibraryInstallResources :exec
UPDATE library_installs SET stack_id = ?, site_id = ?, pg_database = ?, backup_set = ?, updated_at = ? WHERE id = ?;

-- name: SetLibraryInstallRelease :exec
UPDATE library_installs SET version = ?, manifest = ?, prev_manifest = ?, params = ?, domain = ?, pg_pooled = ?, updated_at = ? WHERE id = ?;

-- name: SetLibraryInstallParams :exec
UPDATE library_installs SET params = ?, updated_at = ? WHERE id = ?;

-- name: SetLibraryInstallPooled :exec
UPDATE library_installs SET pg_pooled = ?, updated_at = ? WHERE id = ?;

-- name: DeleteLibraryInstall :exec
DELETE FROM library_installs WHERE id = ?;

-- name: FailStaleLibraryInstalls :exec
UPDATE library_installs SET status = CASE WHEN status = 'upgrading' AND stack_id != '' THEN 'installed' ELSE 'failed' END, error = 'interrupted by a panel restart', updated_at = ?
WHERE status IN ('installing', 'upgrading', 'removing');

-- name: InsertAppKey :exec
INSERT INTO app_keys (id, node_id, public_key, private_key, created_at) VALUES (?, ?, ?, ?, ?);

-- name: GetAppKey :one
SELECT * FROM app_keys WHERE id = ?;

-- name: DeleteAppKey :exec
DELETE FROM app_keys WHERE id = ?;

-- name: PruneAppKeys :exec
DELETE FROM app_keys WHERE app_keys.created_at < sqlc.arg(before) AND app_keys.id NOT IN (SELECT a.key_id FROM apps a WHERE a.key_id IS NOT NULL);

-- name: ListApps :many
SELECT * FROM apps WHERE node_id = ? ORDER BY name;

-- name: GetApp :one
SELECT * FROM apps WHERE id = ?;

-- name: InsertApp :exec
INSERT INTO apps (id, node_id, name, spec, env, token, key_id, host_key, webhook_secret, preview_password, paused, site_id, current_release, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '', '', ?, ?);

-- name: UpdateApp :execrows
UPDATE apps SET spec = @spec, env = @env, token = @token, key_id = @key_id, updated_at = @updated_at
WHERE id = @id AND updated_at = @base;

-- name: SetAppSpec :execrows
UPDATE apps SET spec = @spec, updated_at = @updated_at WHERE id = @id AND updated_at = @base;

-- name: SetAppPaused :execrows
UPDATE apps SET paused = @paused, updated_at = @updated_at WHERE id = @id AND updated_at = @base;

-- name: SetAppWebhookSecret :execrows
UPDATE apps SET webhook_secret = @webhook_secret, updated_at = @updated_at WHERE id = @id AND updated_at = @base;

-- name: SetAppHostKey :exec
UPDATE apps SET host_key = ? WHERE id = ?;

-- name: PinAppHostKey :exec
UPDATE apps SET host_key = ? WHERE id = ? AND host_key = '';

-- name: SetAppSite :exec
UPDATE apps SET site_id = ? WHERE id = ?;

-- name: SetAppCurrentRelease :exec
UPDATE apps SET current_release = ? WHERE id = ?;

-- name: DeleteApp :exec
DELETE FROM apps WHERE id = ?;

-- name: NextAppReleaseSeq :one
SELECT CAST(COALESCE(MAX(seq), 0) + 1 AS INTEGER) FROM app_releases WHERE app_id = ?;

-- name: InsertAppRelease :exec
INSERT INTO app_releases (id, app_id, seq, trigger, actor, ref, commit_sha, status, builder, image, path, container, address, source_release, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetAppRelease :one
SELECT * FROM app_releases WHERE id = ?;

-- name: ListAppReleases :many
SELECT * FROM app_releases WHERE app_id = ? ORDER BY seq DESC LIMIT ?;

-- name: LatestAppRelease :one
SELECT * FROM app_releases WHERE app_id = ? ORDER BY seq DESC LIMIT 1;

-- name: SetAppReleaseJob :exec
UPDATE app_releases SET job_id = ? WHERE id = ?;

-- name: StartAppRelease :exec
UPDATE app_releases SET status = ?, started_at = ? WHERE id = ?;

-- name: SetAppReleaseStatus :exec
UPDATE app_releases SET status = ? WHERE id = ?;

-- name: SetAppReleaseCommit :exec
UPDATE app_releases SET commit_sha = ?, message = ?, author = ?, ref = ? WHERE id = ?;

-- name: SetAppReleaseArtifact :exec
UPDATE app_releases SET image = ?, path = ?, container = ?, address = ? WHERE id = ?;

-- name: FinishAppRelease :exec
UPDATE app_releases SET status = ?, error = ?, finished_at = ? WHERE id = ?;

-- name: PruneAppRelease :exec
UPDATE app_releases SET pruned = 1 WHERE id = ?;

-- name: FailStaleAppReleases :many
UPDATE app_releases SET status = 'failed', error = 'interrupted by a panel restart', finished_at = ? WHERE status IN ('queued', 'building', 'deploying') AND job_id NOT IN (SELECT id FROM jobs WHERE status = 'queued')
RETURNING *;

-- name: InsertPreviewApp :exec
INSERT INTO apps (id, node_id, name, spec, webhook_secret, paused, site_id, current_release, parent_id, preview_number, preview, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, 0, '', '', ?, ?, ?, ?, ?);

-- name: GetPreviewApp :one
SELECT * FROM apps WHERE parent_id = ? AND preview_number = ?;

-- name: ListPreviewApps :many
SELECT * FROM apps WHERE parent_id = ? ORDER BY preview_number;

-- name: ListAllPreviewApps :many
SELECT * FROM apps WHERE node_id = ? AND parent_id != '' ORDER BY name;

-- name: SetAppPreview :execrows
UPDATE apps SET spec = @spec, preview = @preview, updated_at = @updated_at WHERE id = @id AND updated_at = @base;

-- name: LastSettledAppRelease :one
SELECT * FROM app_releases WHERE app_id = ? AND status IN ('succeeded', 'failed', 'canceled') ORDER BY seq DESC LIMIT 1;

-- name: ListRecentAppReleases :many
SELECT a.name AS app_name, r.seq, r.trigger, r.actor, r.commit_sha, r.message, r.status, r.error, r.created_at, r.finished_at
FROM app_releases r JOIN apps a ON a.id = r.app_id
WHERE r.created_at >= ?
ORDER BY r.created_at DESC
LIMIT ?;

-- name: SetAppReleaseTree :exec
UPDATE app_releases SET source_tree = ? WHERE id = ?;

-- name: SetAppPreviewPassword :exec
UPDATE apps SET preview_password = ? WHERE id = ?;

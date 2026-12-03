-- name: ListImageChecks :many
SELECT * FROM image_checks WHERE node_id = ?;

-- name: UpsertImageCheck :exec
INSERT INTO image_checks (node_id, runtime, image, remote_digest, error, newer_tags, tags_error, checked_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (node_id, runtime, image) DO UPDATE SET
    remote_digest = excluded.remote_digest,
    error = excluded.error,
    newer_tags = CASE WHEN excluded.error != '' OR excluded.tags_error != '' THEN image_checks.newer_tags ELSE excluded.newer_tags END,
    tags_error = excluded.tags_error,
    checked_at = excluded.checked_at;

-- name: PruneImageChecks :exec
DELETE FROM image_checks WHERE node_id = ? AND checked_at < ?;

-- name: ListUpdatePolicies :many
SELECT * FROM update_policies WHERE node_id = ?;

-- name: UpsertUpdatePolicy :exec
INSERT INTO update_policies (node_id, runtime, name, policy, follow, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (node_id, runtime, name) DO UPDATE SET
    policy = excluded.policy,
    follow = excluded.follow,
    updated_at = excluded.updated_at;

-- name: DeleteUpdatePolicy :exec
DELETE FROM update_policies WHERE node_id = ? AND runtime = ? AND name = ?;

-- name: RenameUpdatePolicy :exec
UPDATE OR REPLACE update_policies SET name = @new_name
WHERE node_id = @node_id AND runtime = @runtime AND name = @name;

-- name: ListImageSkips :many
SELECT * FROM image_skips WHERE node_id = ?;

-- name: AddImageSkip :exec
INSERT INTO image_skips (node_id, runtime, repo, tag, reason, created_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (node_id, runtime, repo, tag) DO UPDATE SET
    reason = excluded.reason,
    created_at = excluded.created_at;

-- name: DeleteImageSkip :exec
DELETE FROM image_skips WHERE node_id = ? AND runtime = ? AND repo = ? AND tag = ?;

-- name: PruneImageSkips :exec
DELETE FROM image_skips WHERE node_id = ? AND created_at < ?;

-- name: SetImageSecurity :exec
UPDATE image_checks SET security_candidate = ?, security_image = ?, security_tag = ?, security_fixes = ?, security_error = ?, security_checked_at = ?
WHERE node_id = ? AND runtime = ? AND image = ?;

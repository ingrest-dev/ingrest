-- name: ListVulnTargets :many
SELECT * FROM vuln_targets WHERE node_id = ? ORDER BY kind, name;

-- name: GetVulnTarget :one
SELECT * FROM vuln_targets WHERE id = ?;

-- name: GetVulnTargetByKey :one
SELECT * FROM vuln_targets WHERE node_id = ? AND key = ?;

-- name: InsertVulnTarget :exec
INSERT INTO vuln_targets (id, node_id, key, kind, name, runtime, image, image_id, path, os, sites, packages, error, exposed, gone, scanned_at, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?);

-- name: UpdateVulnTarget :exec
UPDATE vuln_targets SET name = ?, runtime = ?, image = ?, image_id = ?, path = ?, os = ?, sites = ?, packages = ?, error = ?, exposed = ?, gone = 0, scanned_at = ? WHERE id = ?;

-- name: SetVulnTargetFingerprint :exec
UPDATE vuln_targets SET fingerprint = ?, inputs = ? WHERE id = ?;

-- name: SetVulnTargetError :exec
UPDATE vuln_targets SET error = ? WHERE id = ?;

-- name: TouchVulnTarget :exec
UPDATE vuln_targets SET name = ?, sites = ?, exposed = ?, gone = 0 WHERE id = ?;

-- name: SetVulnTargetGone :exec
UPDATE vuln_targets SET gone = 1 WHERE id = ?;

-- name: DeleteVulnTarget :exec
DELETE FROM vuln_targets WHERE id = ?;

-- name: ListVulnFindings :many
SELECT * FROM vuln_findings WHERE node_id = ? AND status IN (sqlc.slice('statuses'));

-- name: ListVulnFindingsByTarget :many
SELECT * FROM vuln_findings WHERE target_id = ?;

-- name: ListVulnFindingsByVuln :many
SELECT * FROM vuln_findings WHERE node_id = ? AND vuln_id = ?;

-- name: GetVulnFinding :one
SELECT * FROM vuln_findings WHERE id = ?;

-- name: InsertVulnFinding :exec
INSERT INTO vuln_findings (id, node_id, target_id, vuln_id, source, pkg, version, pkg_path, ecosystem, class, role, dev, direct, severity, cvss, cvss_vector,
    title, description, fixed_version, url, published, status, first_seen, last_seen)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateVulnFinding :exec
UPDATE vuln_findings SET source = ?, ecosystem = ?, class = ?, role = ?, dev = ?, direct = ?, severity = ?, cvss = ?, cvss_vector = ?, title = ?, description = ?,
    fixed_version = ?, url = ?, published = ?, status = ?, last_seen = ?, fixed_at = ? WHERE id = ?;

-- name: SetVulnFindingStatus :exec
UPDATE vuln_findings SET status = ?, fixed_at = ? WHERE id = ?;

-- name: CloseVulnFindingsOfTarget :exec
UPDATE vuln_findings SET status = 'fixed', fixed_at = ? WHERE target_id = ? AND status = 'open';

-- name: DeleteVulnFindings :exec
DELETE FROM vuln_findings WHERE node_id = ? AND id IN (sqlc.slice('ids'));

-- name: PruneVulnFindings :exec
DELETE FROM vuln_findings WHERE node_id = ? AND status = 'fixed' AND fixed_at < ?;

-- name: PruneVulnTargets :exec
DELETE FROM vuln_targets WHERE vuln_targets.node_id = ? AND gone = 1 AND NOT EXISTS (SELECT 1 FROM vuln_findings f WHERE f.target_id = vuln_targets.id AND f.status = 'open') AND NOT EXISTS (SELECT 1 FROM vuln_responses r WHERE r.node_id = vuln_targets.node_id AND r.subject = 'target:' || vuln_targets.id AND r.kind = 'stop' AND r.state = 'active');

-- name: ListVulnIgnores :many
SELECT * FROM vuln_ignores WHERE node_id = ? ORDER BY created_at DESC;

-- name: GetVulnIgnore :one
SELECT * FROM vuln_ignores WHERE id = ?;

-- name: InsertVulnIgnore :exec
INSERT INTO vuln_ignores (id, node_id, vuln_id, pkg, target_id, reason, expires_at, actor, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: DeleteVulnIgnore :exec
DELETE FROM vuln_ignores WHERE id = ?;

-- name: PruneVulnIgnores :exec
DELETE FROM vuln_ignores WHERE node_id = ? AND expires_at IS NOT NULL AND expires_at < ?;

-- name: SetVulnFindingsIgnored :exec
UPDATE vuln_findings SET status = ? WHERE node_id = ? AND id IN (sqlc.slice('ids'));

-- name: ListVulnResponses :many
SELECT * FROM vuln_responses WHERE node_id = ? AND state IN (sqlc.slice('states')) ORDER BY created_at DESC;

-- name: ListRecentVulnResponses :many
SELECT * FROM vuln_responses WHERE node_id = ? ORDER BY created_at DESC LIMIT ?;

-- name: GetVulnResponse :one
SELECT * FROM vuln_responses WHERE id = ?;

-- name: InsertVulnResponse :exec
INSERT INTO vuln_responses (id, node_id, kind, subject, subject_id, subject_name, policy_id, policy_name, vulns, state, due_at, prev_maintenance, auto_restore, note, ai, actor, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateVulnResponse :exec
UPDATE vuln_responses SET vulns = ?, state = ?, due_at = ?, prev_maintenance = ?, auto_restore = ?, note = ?, ai = ?, actor = ?, updated_at = ?, acted_at = ?, closed_at = ? WHERE id = ?;

-- name: PruneVulnResponses :exec
DELETE FROM vuln_responses WHERE node_id = ? AND closed_at IS NOT NULL AND closed_at < ?;

-- name: CountVulnData :one
SELECT
  (SELECT count(*) FROM vuln_targets t WHERE t.node_id = @node_id) AS targets,
  (SELECT count(*) FROM vuln_findings f WHERE f.node_id = @node_id) AS findings,
  (SELECT count(*) FROM vuln_ignores i WHERE i.node_id = @node_id) AS ignores,
  (SELECT count(*) FROM vuln_responses r WHERE r.node_id = @node_id) AS responses;

-- name: DeleteVulnTargetsOfNode :exec
DELETE FROM vuln_targets WHERE node_id = ?;

-- name: DeleteVulnFindingsOfNode :exec
DELETE FROM vuln_findings WHERE node_id = ?;

-- name: DeleteVulnIgnoresOfNode :exec
DELETE FROM vuln_ignores WHERE node_id = ?;

-- name: DeleteVulnResponsesOfNode :exec
DELETE FROM vuln_responses WHERE node_id = ?;

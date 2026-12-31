-- name: AddGuardFinding :one
INSERT INTO guard_findings (id, node_id, fingerprint, rule, severity, workload, binary, args, parent, chain, target, uid, count, first_seen, last_seen)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (node_id, fingerprint) DO UPDATE SET
    count = count + excluded.count, last_seen = excluded.last_seen, args = excluded.args, parent = excluded.parent,
    chain = excluded.chain, uid = excluded.uid, severity = excluded.severity
RETURNING id, first_seen, count;

-- name: ListGuardFindings :many
SELECT * FROM guard_findings
WHERE node_id = @node_id AND last_seen >= @since
  AND (@rule = '' OR rule = @rule)
  AND (@severity = '' OR severity = @severity)
  AND (@query = '' OR instr(lower(workload), lower(@query)) > 0 OR instr(lower(binary), lower(@query)) > 0 OR instr(lower(target), lower(@query)) > 0)
ORDER BY last_seen DESC, id LIMIT @lim;

-- name: GetGuardFinding :one
SELECT * FROM guard_findings WHERE node_id = ? AND id = ?;

-- name: CountGuardFindings :many
SELECT severity, COUNT(*) AS n FROM guard_findings WHERE node_id = ? AND last_seen >= ? GROUP BY severity;

-- name: DeleteGuardFinding :one
DELETE FROM guard_findings WHERE node_id = ? AND id = ? RETURNING fingerprint;

-- name: PruneGuardFindings :exec
DELETE FROM guard_findings WHERE node_id = ? AND last_seen < ?;

-- name: ClearGuardFindings :exec
DELETE FROM guard_findings WHERE node_id = ?;

-- name: TrimGuardFindings :exec
DELETE FROM guard_findings WHERE guard_findings.node_id = @node_id AND guard_findings.id IN (
    SELECT g.id FROM guard_findings g WHERE g.node_id = @node_id AND g.severity = @severity ORDER BY g.last_seen DESC, g.id LIMIT -1 OFFSET @keep
);

-- name: ReportFirewallDropSources :many
SELECT ip, CAST(SUM(packets) AS INTEGER) AS packets
FROM firewall_drops WHERE node_id = ? AND at >= ?
GROUP BY ip ORDER BY packets DESC, ip LIMIT ?;

-- name: ReportFirewallDropPorts :many
SELECT protocol, port, CAST(SUM(packets) AS INTEGER) AS packets
FROM firewall_drops WHERE node_id = ? AND at >= ? AND port > 0
GROUP BY protocol, port ORDER BY packets DESC, port LIMIT ?;

-- name: ReportIncidentsOpened :many
SELECT i.rule_id, COALESCE(r.kind, '') AS kind, i.severity, COUNT(*) AS total
FROM alert_incidents i LEFT JOIN alert_rules r ON r.id = i.rule_id
WHERE i.started_at >= ?
GROUP BY i.rule_id, r.kind, i.severity;

-- name: ReportIncidentsResolved :many
SELECT severity, COUNT(*) AS total
FROM alert_incidents WHERE resolved_at IS NOT NULL AND resolved_at >= ?
GROUP BY severity;

-- name: ReportGuardFindingsByRule :many
SELECT rule, severity, COUNT(*) AS total
FROM guard_findings WHERE node_id = ? AND last_seen >= ?
GROUP BY rule, severity ORDER BY total DESC, rule LIMIT ?;

-- name: ReportGuardCritical :many
SELECT rule, COUNT(*) AS total
FROM guard_findings WHERE node_id = ? AND last_seen >= ? AND severity = 'critical'
GROUP BY rule ORDER BY total DESC, rule;

-- name: ReportGuardFindingsByWorkload :many
SELECT workload, COUNT(*) AS total
FROM guard_findings WHERE node_id = ? AND last_seen >= ?
GROUP BY workload ORDER BY total DESC, workload LIMIT ?;

-- name: ReportNewDestinations :one
SELECT COUNT(*) FROM egress_destinations WHERE node_id = ? AND first_seen >= ?;

-- name: ReportFailedJobs :many
SELECT kind, COUNT(*) AS total
FROM jobs WHERE node_id = ? AND status = 'failed' AND finished_at >= ?
GROUP BY kind ORDER BY total DESC, kind LIMIT ?;

-- name: ReportFailedSignIns :one
SELECT COUNT(*) AS total, COUNT(DISTINCT ip) AS ips
FROM audit_log
WHERE created_at >= ? AND status >= 400
  AND operation IN ('login', 'loginTOTP', 'loginRecovery', 'finishPasskeyLogin');

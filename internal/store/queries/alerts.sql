-- name: ListAlertChannels :many
SELECT * FROM alert_channels WHERE node_id = ? ORDER BY created_at;

-- name: GetAlertChannel :one
SELECT * FROM alert_channels WHERE id = ?;

-- name: InsertAlertChannel :exec
INSERT INTO alert_channels (id, node_id, name, kind, config, secret, enabled, min_severity, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateAlertChannel :exec
UPDATE alert_channels SET name = ?, config = ?, secret = ?, enabled = ?, min_severity = ?, updated_at = ? WHERE id = ?;

-- name: SetAlertChannelResult :exec
UPDATE alert_channels SET last_sent_at = ?, last_error = ? WHERE id = ?;

-- name: DeleteAlertChannel :exec
DELETE FROM alert_channels WHERE id = ?;

-- name: ListAlertRules :many
SELECT * FROM alert_rules WHERE node_id = ? ORDER BY created_at, name;

-- name: GetAlertRule :one
SELECT * FROM alert_rules WHERE id = ?;

-- name: CountAlertRules :one
SELECT count(*) FROM alert_rules WHERE node_id = ?;

-- name: InsertAlertRule :exec
INSERT INTO alert_rules (id, node_id, name, kind, params, severity, channels, channels_only, enabled, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateAlertRule :exec
UPDATE alert_rules SET name = ?, params = ?, severity = ?, channels = ?, channels_only = ?, enabled = ?, updated_at = ? WHERE id = ?;

-- name: SetAlertRuleEnabled :exec
UPDATE alert_rules SET enabled = ?, updated_at = ? WHERE id = ?;

-- name: DeleteAlertRule :exec
DELETE FROM alert_rules WHERE id = ?;

-- name: ListFiringIncidents :many
SELECT * FROM alert_incidents WHERE status = 'firing' ORDER BY started_at DESC;

-- name: ListResolvedIncidents :many
SELECT * FROM alert_incidents WHERE status = 'resolved' ORDER BY coalesce(resolved_at, started_at) DESC LIMIT ?;

-- name: GetAlertIncident :one
SELECT * FROM alert_incidents WHERE id = ?;

-- name: InsertAlertIncident :exec
INSERT INTO alert_incidents (id, rule_id, key, severity, title, detail, link, value, status, started_at, resolved_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateIncidentState :exec
UPDATE alert_incidents SET title = ?, detail = ?, link = ?, value = ?, severity = ? WHERE id = ?;

-- name: ResolveIncident :exec
UPDATE alert_incidents SET status = 'resolved', resolved_at = ? WHERE id = ?;

-- name: AckIncident :exec
UPDATE alert_incidents SET acked_at = ?, acked_by = ? WHERE id = ?;

-- name: MuteIncident :exec
UPDATE alert_incidents SET muted_until = ? WHERE id = ?;

-- name: MarkIncidentNotified :exec
UPDATE alert_incidents SET notified_at = ?, notifications = notifications + 1, digest = 0 WHERE id = ?;

-- name: SetIncidentDigest :exec
UPDATE alert_incidents SET digest = ? WHERE id = ?;

-- name: SetIncidentAI :exec
UPDATE alert_incidents SET ai = ? WHERE id = ?;

-- name: LatestIncidentAI :one
SELECT ai FROM alert_incidents
WHERE rule_id = ? AND key = ? AND id <> ? AND ai <> '' AND started_at >= ?
ORDER BY started_at DESC LIMIT 1;

-- name: ListDigestIncidents :many
SELECT * FROM alert_incidents WHERE digest = 1 ORDER BY started_at;

-- name: PruneResolvedIncidents :exec
DELETE FROM alert_incidents WHERE status = 'resolved' AND resolved_at < ?;

-- name: ListAlertReads :many
SELECT incident_id FROM alert_reads WHERE actor = ?;

-- name: MarkAlertRead :exec
INSERT INTO alert_reads (actor, incident_id, read_at)
SELECT ?, id, ? FROM alert_incidents WHERE id = ?
ON CONFLICT (actor, incident_id) DO NOTHING;


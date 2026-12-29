-- name: AddEgressDestination :one
INSERT INTO egress_destinations (id, node_id, workload, binary, host, uncertain, ip, port, proto, asn, org, country, category, conns, first_seen, last_seen)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (node_id, workload, binary, ip, port, proto) DO UPDATE SET
    conns = conns + excluded.conns, last_seen = excluded.last_seen,
    host = CASE WHEN excluded.host != '' THEN excluded.host ELSE host END,
    uncertain = CASE WHEN excluded.host != '' THEN excluded.uncertain ELSE uncertain END,
    category = CASE WHEN excluded.category != '' THEN excluded.category ELSE category END
RETURNING first_seen;

-- name: ListEgressDestinations :many
SELECT * FROM egress_destinations
WHERE node_id = @node_id AND last_seen >= @since
  AND (@workload = '' OR workload = @workload)
  AND (@query = '' OR instr(lower(host), lower(@query)) > 0 OR instr(ip, @query) > 0 OR instr(lower(binary), lower(@query)) > 0 OR instr(lower(org), lower(@query)) > 0)
ORDER BY last_seen DESC, id LIMIT @lim;

-- name: EgressKnownBefore :one
SELECT COUNT(*) FROM egress_destinations WHERE node_id = ? AND workload = ? AND first_seen < ?;

-- name: EgressHostKnown :one
SELECT COUNT(*) FROM egress_destinations
WHERE node_id = ? AND workload = ? AND binary = ? AND host = ? AND port = ? AND proto = ? AND first_seen < ?;

-- name: EgressASNKnown :one
SELECT COUNT(*) FROM egress_destinations
WHERE node_id = ? AND workload = ? AND binary = ? AND asn = ? AND port = ? AND proto = ? AND first_seen < ?;

-- name: ListEgressPatterns :many
SELECT DISTINCT host FROM egress_destinations WHERE node_id = ? AND workload = ? AND host != '' AND uncertain = 0;

-- name: ListEgressIPs :many
SELECT DISTINCT ip FROM egress_destinations WHERE node_id = ? AND workload = ? AND (host = '' OR uncertain != 0);

-- name: AddEgressStat :exec
INSERT INTO egress_stats (node_id, workload, hour, conns, queries, nxdomain, servfail, blocked, cached)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (node_id, workload, hour) DO UPDATE SET
    conns = conns + excluded.conns, queries = queries + excluded.queries,
    nxdomain = nxdomain + excluded.nxdomain, servfail = servfail + excluded.servfail, blocked = blocked + excluded.blocked, cached = cached + excluded.cached;

-- name: ListEgressStats :many
SELECT * FROM egress_stats WHERE node_id = @node_id AND hour >= @since ORDER BY hour, workload;

-- name: AddDNSName :one
INSERT INTO dns_names (id, node_id, workload, name, category, queries, nxdomain, servfail, blocked, cached, latency_us, first_seen, last_seen)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (node_id, workload, name) DO UPDATE SET
    queries = queries + excluded.queries, nxdomain = nxdomain + excluded.nxdomain, servfail = servfail + excluded.servfail,
    blocked = blocked + excluded.blocked, cached = cached + excluded.cached, latency_us = latency_us + excluded.latency_us,
    last_seen = excluded.last_seen
RETURNING first_seen;

-- name: DNSNameKnown :one
SELECT EXISTS (SELECT 1 FROM dns_names WHERE node_id = ? AND workload = ? AND name = ?);

-- name: CountDNSNames :many
SELECT workload, COUNT(*) AS names FROM dns_names WHERE node_id = ? GROUP BY workload;

-- name: TrimDNSNames :exec
DELETE FROM dns_names WHERE dns_names.node_id = @node_id AND dns_names.id IN (
    SELECT d.id FROM dns_names d WHERE d.node_id = @node_id AND d.workload = @workload ORDER BY d.last_seen DESC, d.id LIMIT -1 OFFSET @keep
);

-- name: ListDNSNames :many
SELECT * FROM dns_names
WHERE node_id = @node_id AND last_seen >= @since
  AND (@workload = '' OR workload = @workload)
  AND (@query = '' OR instr(lower(name), lower(@query)) > 0)
ORDER BY last_seen DESC, id LIMIT @lim;

-- name: PruneEgressDestinations :exec
DELETE FROM egress_destinations WHERE node_id = ? AND last_seen < ?;

-- name: PruneEgressStats :exec
DELETE FROM egress_stats WHERE node_id = ? AND hour < ?;

-- name: PruneDNSNames :exec
DELETE FROM dns_names WHERE node_id = ? AND last_seen < ?;

-- name: ClearEgressDestinations :exec
DELETE FROM egress_destinations WHERE node_id = ?;

-- name: ClearEgressStats :exec
DELETE FROM egress_stats WHERE node_id = ?;

-- name: ClearDNSNames :exec
DELETE FROM dns_names WHERE node_id = ?;

-- name: ListEgressRules :many
SELECT * FROM egress_rules WHERE node_id = ? ORDER BY created_at, id;

-- name: GetEgressRule :one
SELECT * FROM egress_rules WHERE id = ? AND node_id = ?;

-- name: CreateEgressRule :exec
INSERT INTO egress_rules (id, node_id, workload, name, action, answers, note, enabled, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateEgressRule :execrows
UPDATE egress_rules SET workload = ?, name = ?, action = ?, answers = ?, note = ?, enabled = ?, updated_at = ?
WHERE id = ? AND node_id = ?;

-- name: DeleteEgressRule :execrows
DELETE FROM egress_rules WHERE id = ? AND node_id = ?;

-- name: ListEgressPolicies :many
SELECT * FROM egress_policies WHERE node_id = ? ORDER BY workload;

-- name: UpsertEgressPolicy :exec
INSERT INTO egress_policies (id, node_id, workload, mode, domains, cidrs, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (node_id, workload) DO UPDATE SET mode = excluded.mode, domains = excluded.domains, cidrs = excluded.cidrs, updated_at = excluded.updated_at;

-- name: DeleteEgressPolicy :execrows
DELETE FROM egress_policies WHERE node_id = ? AND workload = ?;

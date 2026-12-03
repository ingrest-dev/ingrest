-- name: InsertShieldEvent :exec
INSERT INTO shield_events (id, node_id, at, source, action, log_only, rule_id, ip, country, asn, site, host, method, uri, user_agent, status, detail, ja4)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListShieldEvents :many
SELECT * FROM shield_events
WHERE node_id = sqlc.arg(node_id) AND id < sqlc.arg(before)
  AND (CAST(sqlc.arg(ip) AS TEXT) = '' OR ip = sqlc.arg(ip))
  AND (CAST(sqlc.arg(action) AS TEXT) = '' OR action = sqlc.arg(action))
  AND (CAST(sqlc.arg(site) AS TEXT) = '' OR site = sqlc.arg(site))
ORDER BY id DESC
LIMIT sqlc.arg(lim);

-- name: AddShieldStats :exec
INSERT INTO shield_stats (node_id, bucket, requests, blocked, limited, logged, challenged, passed)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (node_id, bucket) DO UPDATE SET
    requests = requests + excluded.requests,
    blocked = blocked + excluded.blocked,
    limited = limited + excluded.limited,
    logged = logged + excluded.logged,
    challenged = challenged + excluded.challenged,
    passed = passed + excluded.passed;

-- name: ListShieldStats :many
SELECT * FROM shield_stats WHERE node_id = ? AND bucket >= ? ORDER BY bucket;

-- name: AddShieldRuleHits :exec
INSERT INTO shield_rule_hits (node_id, rule_id, bucket, hits)
VALUES (?, ?, ?, ?)
ON CONFLICT (node_id, rule_id, bucket) DO UPDATE SET hits = hits + excluded.hits;

-- name: SumShieldRuleHits :many
SELECT rule_id, CAST(SUM(hits) AS INTEGER) AS hits FROM shield_rule_hits
WHERE node_id = ? AND bucket >= ?
GROUP BY rule_id;

-- name: TopShieldASN :many
SELECT asn, country, CAST(MIN(ip) AS TEXT) AS sample_ip, COUNT(*) AS events, COUNT(DISTINCT ip) AS ips FROM shield_events
WHERE node_id = ? AND at >= ? AND log_only = 0 AND action IN ('block', 'ban', 'limit', 'autoban', 'ssh', 'waf') AND asn > 0
GROUP BY asn
ORDER BY events DESC
LIMIT ?;

-- name: TopShieldCountries :many
SELECT country, COUNT(*) AS events, COUNT(DISTINCT ip) AS ips FROM shield_events
WHERE node_id = ? AND at >= ? AND log_only = 0 AND action IN ('block', 'ban', 'limit', 'autoban', 'ssh', 'waf') AND country != ''
GROUP BY country
ORDER BY events DESC
LIMIT ?;

-- name: PurgeShieldEvents :execrows
DELETE FROM shield_events WHERE at < ?;

-- name: TrimShieldEvents :execrows
DELETE FROM shield_events WHERE id IN (
    SELECT id FROM shield_events ORDER BY id DESC LIMIT -1 OFFSET ?
);

-- name: PurgeShieldStats :exec
DELETE FROM shield_stats WHERE bucket < ?;

-- name: PurgeShieldRuleHits :exec
DELETE FROM shield_rule_hits WHERE bucket < ?;

-- name: CountShieldEventsSince :one
SELECT count(*) FROM shield_events WHERE action = ? AND at >= ?;

-- name: ListShieldEventsBetween :many
SELECT * FROM shield_events
WHERE node_id = sqlc.arg(node_id) AND at >= sqlc.arg(from_at) AND at <= sqlc.arg(to_at)
ORDER BY at DESC
LIMIT sqlc.arg(lim);

-- name: ListShieldEventsAfter :many
SELECT * FROM shield_events
WHERE node_id = sqlc.arg(node_id) AND id > sqlc.arg(after_id) AND at >= sqlc.arg(since)
ORDER BY id
LIMIT sqlc.arg(lim);

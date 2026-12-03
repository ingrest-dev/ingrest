-- name: GetSiteStat :one
SELECT * FROM site_stats WHERE site = ? AND hour = ?;

-- name: UpsertSiteStat :exec
INSERT INTO site_stats (site, hour, requests, s2xx, s3xx, s4xx, s5xx, bytes, blocked, bots, blocked_bots, cache_hits, cache_lookups, latency)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (site, hour) DO UPDATE SET
    requests = excluded.requests, s2xx = excluded.s2xx, s3xx = excluded.s3xx, s4xx = excluded.s4xx, s5xx = excluded.s5xx,
    bytes = excluded.bytes, blocked = excluded.blocked, bots = excluded.bots, blocked_bots = excluded.blocked_bots, cache_hits = excluded.cache_hits,
    cache_lookups = excluded.cache_lookups, latency = excluded.latency;

-- name: ListSiteStats :many
SELECT * FROM site_stats WHERE site = @site AND hour >= @from_hour AND hour < @to_hour ORDER BY hour;

-- name: GetSiteVisitors :one
SELECT * FROM site_visitors WHERE site = ? AND day = ?;

-- name: UpsertSiteVisitors :exec
INSERT INTO site_visitors (site, day, sketch, count) VALUES (?, ?, ?, ?)
ON CONFLICT (site, day) DO UPDATE SET sketch = excluded.sketch, count = excluded.count;

-- name: ListSiteVisitors :many
SELECT site, day, count FROM site_visitors WHERE site = @site AND day >= @from_day AND day < @to_day ORDER BY day;

-- name: SiteTopKeys :many
SELECT key FROM site_tops WHERE site = ? AND day = ? AND kind = ?;

-- name: AddSiteTop :exec
INSERT INTO site_tops (site, day, kind, key, count) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (site, day, kind, key) DO UPDATE SET count = count + excluded.count;

-- name: SiteTops :many
SELECT key, CAST(sum(count) AS INTEGER) AS total FROM site_tops
WHERE site = @site AND kind = @kind AND day >= @from_day AND day < @to_day
GROUP BY key ORDER BY total DESC, key LIMIT @lim;

-- name: SiteTopTotals :many
SELECT kind, CAST(sum(count) AS INTEGER) AS total FROM site_tops
WHERE site = @site AND day >= @from_day AND day < @to_day
GROUP BY kind;

-- name: PruneSiteStats :exec
DELETE FROM site_stats WHERE hour < ?;

-- name: PruneSiteVisitors :exec
DELETE FROM site_visitors WHERE day < ?;

-- name: PruneSiteTops :exec
DELETE FROM site_tops WHERE day < ?;

-- name: TopKeysRange :many
SELECT site, key, CAST(sum(count) AS INTEGER) AS total FROM site_tops
WHERE kind = @kind AND day >= @from_day AND day < @to_day
GROUP BY site, key;

-- name: TopFirstDays :many
SELECT site, CAST(min(day) AS INTEGER) AS first_day FROM site_tops WHERE kind = @kind GROUP BY site;

-- name: ListAllSiteStats :many
SELECT * FROM site_stats WHERE hour >= @from_hour AND hour < @to_hour ORDER BY site, hour;

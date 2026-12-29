-- name: GetFirewallState :one
SELECT * FROM firewall_state WHERE node_id = ?;

-- name: SaveFirewallState :exec
INSERT INTO firewall_state (node_id, confirmed, pending, deadline, updated_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (node_id) DO UPDATE SET
    confirmed = excluded.confirmed,
    pending = excluded.pending,
    deadline = excluded.deadline,
    updated_at = excluded.updated_at;

-- name: ListFirewallEntries :many
SELECT * FROM firewall_entries
WHERE node_id = ? AND set_name = ? AND (expires_at IS NULL OR expires_at > ?)
ORDER BY created_at DESC;

-- name: ListFirewallCIDRs :many
SELECT cidr FROM firewall_entries
WHERE node_id = ? AND set_name = ? AND (expires_at IS NULL OR expires_at > ?);

-- name: CountAutoFirewallEntries :one
SELECT COUNT(*) FROM firewall_entries
WHERE node_id = ? AND set_name = ? AND source != 'manual' AND (expires_at IS NULL OR expires_at > ?);

-- name: FirstExpiringFirewallEntries :many
SELECT id, cidr FROM firewall_entries
WHERE node_id = ? AND set_name = ? AND source != 'manual' AND (expires_at IS NULL OR expires_at > ?)
ORDER BY expires_at IS NULL, expires_at, created_at, id
LIMIT ?;

-- name: ListActiveFirewallEntries :many
SELECT set_name, cidr, expires_at FROM firewall_entries
WHERE node_id = ? AND (expires_at IS NULL OR expires_at > ?)
ORDER BY set_name, cidr;

-- name: GetFirewallEntry :one
SELECT * FROM firewall_entries WHERE id = ? AND node_id = ?;

-- name: InsertFirewallEntry :exec
INSERT INTO firewall_entries (id, node_id, set_name, cidr, comment, source, expires_at, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: DeleteFirewallEntry :execrows
DELETE FROM firewall_entries WHERE id = ? AND node_id = ?;

-- name: PurgeExpiredFirewallEntries :execrows
DELETE FROM firewall_entries WHERE expires_at IS NOT NULL AND expires_at <= ?;

-- name: UpdateFirewallEntry :execrows
UPDATE firewall_entries SET comment = ?, expires_at = ?
WHERE id = ? AND node_id = ? AND (expires_at IS NULL OR expires_at > sqlc.arg(now));

-- name: AddFirewallCounters :exec
INSERT INTO firewall_counters (node_id, rule_key, bucket, packets, bytes)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (node_id, rule_key, bucket) DO UPDATE SET
    packets = packets + excluded.packets,
    bytes = bytes + excluded.bytes;

-- name: SumFirewallCounters :many
SELECT rule_key, CAST(SUM(packets) AS INTEGER) AS packets, CAST(SUM(bytes) AS INTEGER) AS bytes
FROM firewall_counters
WHERE node_id = ? AND bucket >= ?
GROUP BY rule_key;

-- name: PurgeFirewallCounters :exec
DELETE FROM firewall_counters WHERE bucket < ?;

-- name: GetFirewallBan :one
SELECT * FROM firewall_bans WHERE node_id = ? AND ip = ?;

-- name: SaveFirewallBan :exec
INSERT INTO firewall_bans (node_id, ip, count, last_at)
VALUES (?, ?, ?, ?)
ON CONFLICT (node_id, ip) DO UPDATE SET
    count = excluded.count,
    last_at = excluded.last_at;

-- name: ListFirewallBans :many
SELECT * FROM firewall_bans WHERE node_id = ? AND last_at > ?;

-- name: PurgeFirewallBans :exec
DELETE FROM firewall_bans WHERE last_at < ?;

-- name: InsertFirewallDrop :exec
INSERT INTO firewall_drops (id, node_id, at, ip, rule_key, action, protocol, port, packets)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListFirewallDropsBetween :many
SELECT * FROM firewall_drops
WHERE node_id = sqlc.arg(node_id) AND at >= sqlc.arg(from_at) AND at <= sqlc.arg(to_at)
ORDER BY at DESC
LIMIT sqlc.arg(lim);

-- name: ListFirewallDropsAfter :many
SELECT * FROM firewall_drops
WHERE node_id = sqlc.arg(node_id) AND id > sqlc.arg(after_id) AND at >= sqlc.arg(since)
ORDER BY id
LIMIT sqlc.arg(lim);

-- name: PurgeFirewallDrops :execrows
DELETE FROM firewall_drops WHERE at < ?;

-- name: TrimFirewallDrops :execrows
DELETE FROM firewall_drops WHERE id IN (
    SELECT id FROM firewall_drops ORDER BY id DESC LIMIT -1 OFFSET ?
);

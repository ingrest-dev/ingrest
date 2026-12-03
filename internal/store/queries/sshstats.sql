-- name: AddSSHLoginStat :exec
INSERT INTO ssh_login_stats (hour, username, ip, method, count) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (hour, username, ip, method) DO UPDATE SET count = count + excluded.count;

-- name: AddSSHFailureStat :exec
INSERT INTO ssh_failure_stats (hour, ip, count) VALUES (?, ?, ?)
ON CONFLICT (hour, ip) DO UPDATE SET count = count + excluded.count;

-- name: SSHLoginStatsSince :many
SELECT username, ip, method, CAST(SUM(count) AS INTEGER) AS total
FROM ssh_login_stats WHERE hour >= ?
GROUP BY username, ip, method;

-- name: SSHFailureTotalsSince :one
SELECT CAST(COALESCE(SUM(count), 0) AS INTEGER) AS total, COUNT(DISTINCT ip) AS ips
FROM ssh_failure_stats WHERE hour >= ?;

-- name: TopSSHFailuresSince :many
SELECT ip, CAST(SUM(count) AS INTEGER) AS total
FROM ssh_failure_stats WHERE hour >= ?
GROUP BY ip ORDER BY total DESC, ip LIMIT ?;

-- name: PurgeSSHLoginStats :exec
DELETE FROM ssh_login_stats WHERE hour < ?;

-- name: PurgeSSHFailureStats :exec
DELETE FROM ssh_failure_stats WHERE hour < ?;

-- name: TrimSSHFailureStats :execrows
DELETE FROM ssh_failure_stats WHERE rowid IN (
    SELECT rowid FROM ssh_failure_stats ORDER BY hour DESC LIMIT -1 OFFSET ?
);

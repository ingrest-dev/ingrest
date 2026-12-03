-- name: CreateSession :exec
INSERT INTO sessions (id, token_hash, csrf_token, ip, user_agent, created_at, last_seen_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetSessionByHash :one
SELECT * FROM sessions WHERE token_hash = ?;

-- name: TouchSession :exec
UPDATE sessions SET last_seen_at = ?, ip = ? WHERE id = ?;

-- name: SetSessionSudo :exec
UPDATE sessions SET sudo_until = ? WHERE id = ?;

-- name: ListSessions :many
SELECT * FROM sessions ORDER BY last_seen_at DESC;

-- name: DeleteSession :execrows
DELETE FROM sessions WHERE id = ?;

-- name: DeleteOtherSessions :exec
DELETE FROM sessions WHERE id != ?;

-- name: DeleteAllSessions :exec
DELETE FROM sessions;

-- name: DeleteExpiredSessions :exec
DELETE FROM sessions WHERE expires_at < ? OR last_seen_at < ? OR created_at < ?;

-- name: GetSession :one
SELECT * FROM sessions WHERE id = ?;

-- name: CreateTrustedDevice :exec
INSERT INTO trusted_devices (id, token_hash, ip, user_agent, created_at, last_used_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: GetTrustedDeviceByHash :one
SELECT * FROM trusted_devices WHERE token_hash = ?;

-- name: GetTrustedDevice :one
SELECT * FROM trusted_devices WHERE id = ?;

-- name: TouchTrustedDevice :exec
UPDATE trusted_devices SET last_used_at = ?, ip = ? WHERE id = ?;

-- name: ListTrustedDevices :many
SELECT * FROM trusted_devices ORDER BY last_used_at DESC;

-- name: DeleteTrustedDevice :execrows
DELETE FROM trusted_devices WHERE id = ?;

-- name: DeleteAllTrustedDevices :exec
DELETE FROM trusted_devices;

-- name: DeleteExpiredTrustedDevices :exec
DELETE FROM trusted_devices WHERE expires_at < ?;

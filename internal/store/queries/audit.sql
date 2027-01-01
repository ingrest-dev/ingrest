-- name: CreateAuditEntry :exec
INSERT INTO audit_log (id, created_at, source, actor, ip, operation, target, status, details, prev_hash, hash)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: LastAuditHash :one
SELECT hash FROM audit_log ORDER BY id DESC LIMIT 1;

-- name: ListAuditChain :many
SELECT * FROM audit_log WHERE id > sqlc.arg(after_id) ORDER BY id LIMIT sqlc.arg(lim);

-- name: ListAuditRange :many
SELECT * FROM audit_log
WHERE id > sqlc.arg(after_id) AND created_at >= sqlc.arg(from_at) AND created_at <= sqlc.arg(to_at)
ORDER BY id
LIMIT sqlc.arg(lim);

-- name: ListAuditEntries :many
SELECT * FROM audit_log
WHERE id < sqlc.arg(before)
  AND (CAST(sqlc.arg(target) AS TEXT) = '' OR target = sqlc.arg(target))
  AND (CAST(sqlc.arg(actor) AS TEXT) = '' OR actor = sqlc.arg(actor))
  AND (CAST(sqlc.arg(source) AS TEXT) = '' OR source = sqlc.arg(source))
  AND (CAST(sqlc.arg(query) AS TEXT) = '' OR instr(lower(operation), lower(sqlc.arg(query))) > 0 OR instr(lower(target), lower(sqlc.arg(query))) > 0 OR instr(lower(actor), lower(sqlc.arg(query))) > 0)
ORDER BY id DESC
LIMIT sqlc.arg(max_rows);

-- name: UpsertKnownIP :one
INSERT INTO known_ips (ip, first_seen_at, last_seen_at) VALUES (?, ?, ?)
ON CONFLICT (ip) DO UPDATE SET last_seen_at = excluded.last_seen_at
RETURNING first_seen_at;

-- name: ListAuditBetween :many
SELECT * FROM audit_log
WHERE created_at >= sqlc.arg(from_at) AND created_at <= sqlc.arg(to_at)
ORDER BY created_at DESC
LIMIT sqlc.arg(lim);

-- name: ListAuditAfter :many
SELECT * FROM audit_log
WHERE id > sqlc.arg(after_id) AND created_at >= sqlc.arg(since)
ORDER BY id
LIMIT sqlc.arg(lim);

-- name: ListConsoleResets :many
SELECT * FROM audit_log
WHERE id > sqlc.arg(after_id) AND source = 'cli' AND operation LIKE 'console.%'
ORDER BY id
LIMIT 20;

-- name: ListAccountChanges :many
SELECT * FROM audit_log
WHERE id > sqlc.arg(after_id) AND status < 400
  AND (operation IN ('changePassword', 'disableTOTP', 'finishTOTPReplace', 'finishPasskeyRegistration', 'deletePasskey', 'regenerateRecoveryCodes', 'createToken', 'updateToken', 'approveOAuthRequest', 'pairApp', 'createBackupDevice')
    OR operation IN ('finishPasskeyLogin', 'finishPasskeySudo') AND json_extract(details, '$.clone_warning') = 1)
ORDER BY id
LIMIT 20;

-- name: LastAuditID :one
SELECT CAST(COALESCE(MAX(id), '') AS TEXT) AS id FROM audit_log;

-- name: TouchSSHKnown :execrows
UPDATE ssh_known SET last_seen_at = CASE WHEN last_seen_at < sqlc.arg(at) THEN sqlc.arg(at) ELSE last_seen_at END
WHERE username = sqlc.arg(username) AND ip = sqlc.arg(ip);

-- name: InsertSSHKnown :exec
INSERT INTO ssh_known (username, ip, first_seen_at, last_seen_at) VALUES (sqlc.arg(username), sqlc.arg(ip), sqlc.arg(at), sqlc.arg(at))
ON CONFLICT (username, ip) DO NOTHING;

-- name: PruneSSHKnown :exec
DELETE FROM ssh_known WHERE last_seen_at < sqlc.arg(before);

-- name: TouchAPIKnown :execrows
UPDATE api_known SET last_seen_at = CASE WHEN last_seen_at < sqlc.arg(at) THEN sqlc.arg(at) ELSE last_seen_at END, asn = sqlc.arg(asn)
WHERE cred = sqlc.arg(cred) AND net = sqlc.arg(net);

-- name: InsertAPIKnown :execrows
INSERT INTO api_known (cred, net, asn, first_seen_at, last_seen_at) VALUES (sqlc.arg(cred), sqlc.arg(net), sqlc.arg(asn), sqlc.arg(at), sqlc.arg(at))
ON CONFLICT (cred, net) DO NOTHING;

-- name: CountAPIKnown :one
SELECT count(*) FROM api_known WHERE cred = ?;

-- name: CountAPIKnownASN :one
SELECT count(*) FROM api_known WHERE cred = ? AND asn = ?;

-- name: PruneAPIKnown :exec
DELETE FROM api_known WHERE last_seen_at < sqlc.arg(before);

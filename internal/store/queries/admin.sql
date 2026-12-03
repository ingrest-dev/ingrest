-- name: GetAdmin :one
SELECT * FROM admin LIMIT 1;

-- name: CountAdmins :one
SELECT count(*) FROM admin;

-- name: CreateAdmin :exec
INSERT INTO admin (id, username, password_hash, webauthn_user_id, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?);

-- name: UpdateAdminPassword :exec
UPDATE admin SET password_hash = ?, updated_at = ?;

-- name: UpdateAdminUsername :exec
UPDATE admin SET username = ?, updated_at = ?;

-- name: SetAdminTOTP :exec
UPDATE admin SET totp_secret = ?, totp_enabled = ?, totp_last_step = 0, updated_at = ?;

-- name: AdvanceTOTPStep :execrows
UPDATE admin SET totp_last_step = sqlc.arg(step) WHERE totp_last_step < sqlc.arg(step);

-- name: ListRecoveryCodes :many
SELECT * FROM recovery_codes ORDER BY created_at;

-- name: CreateRecoveryCode :exec
INSERT INTO recovery_codes (id, code_hash, created_at) VALUES (?, ?, ?);

-- name: DeleteRecoveryCodes :exec
DELETE FROM recovery_codes;

-- name: UseRecoveryCode :execrows
UPDATE recovery_codes SET used_at = ? WHERE code_hash = ? AND used_at IS NULL;

-- name: CountUnusedRecoveryCodes :one
SELECT count(*) FROM recovery_codes WHERE used_at IS NULL;

-- name: ListWebAuthnCredentials :many
SELECT * FROM webauthn_credentials ORDER BY created_at;

-- name: CountWebAuthnCredentials :one
SELECT count(*) FROM webauthn_credentials;

-- name: CreateWebAuthnCredential :exec
INSERT INTO webauthn_credentials (id, name, credential_id, data, created_at) VALUES (?, ?, ?, ?, ?);

-- name: UpdateWebAuthnCredentialData :exec
UPDATE webauthn_credentials SET data = ?, last_used_at = ? WHERE credential_id = ?;

-- name: RenameWebAuthnCredential :execrows
UPDATE webauthn_credentials SET name = ? WHERE id = ?;

-- name: DeleteWebAuthnCredential :execrows
DELETE FROM webauthn_credentials WHERE id = ?;

-- name: DeleteAllWebAuthnCredentials :exec
DELETE FROM webauthn_credentials;

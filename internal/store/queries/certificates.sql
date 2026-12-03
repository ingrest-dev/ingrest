-- name: GetACMEAccount :one
SELECT * FROM acme_accounts WHERE directory_url = ? AND email = ?;

-- name: DeleteACMEAccount :exec
DELETE FROM acme_accounts WHERE directory_url = ? AND email = ?;

-- name: InsertACMEAccount :exec
INSERT INTO acme_accounts (id, directory_url, email, private_key, registration, created_at)
VALUES (?, ?, ?, ?, ?, ?);

-- name: ListDNSCredentials :many
SELECT * FROM dns_credentials ORDER BY name;

-- name: GetDNSCredential :one
SELECT * FROM dns_credentials WHERE id = ?;

-- name: InsertDNSCredential :exec
INSERT INTO dns_credentials (id, name, provider, secrets, zones, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: UpdateDNSCredential :execrows
UPDATE dns_credentials SET name = ?, provider = ?, secrets = ?, zones = ?, updated_at = ? WHERE id = ?;

-- name: DeleteDNSCredential :execrows
DELETE FROM dns_credentials WHERE id = ?;

-- name: ListCertificates :many
SELECT * FROM certificates WHERE node_id = ? ORDER BY name;

-- name: GetCertificate :one
SELECT * FROM certificates WHERE id = ?;

-- name: InsertCertificate :exec
INSERT INTO certificates (id, node_id, name, source, spec, status, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateCertificateSpec :execrows
UPDATE certificates SET spec = ?, status = ?, renew_at = NULL, ari_checked_at = NULL, failures = 0, last_error = '', updated_at = ? WHERE id = ?;

-- name: SetCertificateIssued :exec
UPDATE certificates SET status = ?, subjects = ?, issuer = ?, serial = ?, not_before = ?, not_after = ?,
    renew_at = ?, ari_checked_at = ?, failures = 0, last_error = '', updated_at = ? WHERE id = ?;

-- name: SetCertificateFailed :exec
UPDATE certificates SET status = ?, failures = failures + 1, last_error = ?, updated_at = ? WHERE id = ?;

-- name: SetCertificateAttempt :exec
UPDATE certificates SET last_attempt_at = ? WHERE id = ?;

-- name: SetCertificateRenewal :exec
UPDATE certificates SET renew_at = ?, ari_checked_at = ? WHERE id = ?;

-- name: DeleteCertificate :execrows
DELETE FROM certificates WHERE id = ?;

-- name: SetCertificateStatus :exec
UPDATE certificates SET status = ?, updated_at = ? WHERE id = ?;

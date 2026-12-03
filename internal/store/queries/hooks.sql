-- name: InsertHookDelivery :exec
INSERT INTO hook_deliveries (id, app_id, stack_id, at, source, event, delivery, status, code, reason, release_id, job_id, ip, duration_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: PruneAppHookDeliveries :exec
DELETE FROM hook_deliveries WHERE hook_deliveries.app_id = sqlc.arg(app_id) AND hook_deliveries.id NOT IN (
    SELECT h.id FROM hook_deliveries h WHERE h.app_id = sqlc.arg(app_id) ORDER BY h.id DESC LIMIT sqlc.arg(keep)
);

-- name: ListAppHookDeliveries :many
SELECT * FROM hook_deliveries WHERE app_id = ? ORDER BY id DESC LIMIT ?;

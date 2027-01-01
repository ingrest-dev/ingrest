-- name: CreateMCPPlan :exec
INSERT INTO mcp_plans (id, tool, summary, owner, actor, method, path, args, args_hash, status, created_at, expires_at, target, preview)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetMCPPlan :one
SELECT * FROM mcp_plans WHERE id = ?;

-- name: CountActiveMCPPlans :one
SELECT count(*) FROM mcp_plans WHERE owner = ? AND status IN ('planned', 'pending', 'approved') AND expires_at > ?;

-- name: MCPPlanBytes :one
SELECT CAST(coalesce(sum(length(args)), 0) AS INTEGER) FROM mcp_plans WHERE owner = ? AND created_at > ?;

-- name: ConsumeMCPPlan :execrows
UPDATE mcp_plans SET status = 'executed'
WHERE id = sqlc.arg(id) AND owner = sqlc.arg(owner) AND tool = sqlc.arg(tool) AND args_hash = sqlc.arg(args_hash)
  AND (status = 'approved' OR status = 'planned' AND NOT CAST(sqlc.arg(confirm) AS BOOLEAN)) AND expires_at > sqlc.arg(expires_at);

-- name: ReleaseMCPPlan :exec
UPDATE mcp_plans SET status = sqlc.arg(status), result = sqlc.arg(result) WHERE id = sqlc.arg(id) AND status = 'executed';

-- name: SetMCPPlanResult :exec
UPDATE mcp_plans SET result = ? WHERE id = ?;

-- name: DecideMCPPlan :execrows
UPDATE mcp_plans SET status = ?, decided_at = ?, decided_by = ?, expires_at = ?
WHERE id = ? AND status = 'pending' AND expires_at > ?;

-- name: ExpireMCPPlans :execrows
UPDATE mcp_plans SET status = 'expired' WHERE status IN ('planned', 'pending', 'approved') AND expires_at <= ?;

-- name: PruneMCPPlans :exec
DELETE FROM mcp_plans WHERE created_at < ?;

-- name: ListMCPPlans :many
SELECT * FROM mcp_plans
WHERE status != 'planned' AND (CAST(sqlc.arg(status) AS TEXT) = '' OR status = sqlc.arg(status))
ORDER BY status = 'pending' DESC, created_at DESC
LIMIT sqlc.arg(lim);

-- name: InsertMCPCall :exec
INSERT INTO mcp_calls (id, created_at, actor, tool, node, status, failed, request_bytes, response_bytes, duration_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListMCPCalls :many
SELECT * FROM mcp_calls
WHERE id < sqlc.arg(before)
  AND (CAST(sqlc.arg(actor) AS TEXT) = '' OR actor = sqlc.arg(actor))
  AND (CAST(sqlc.arg(tool) AS TEXT) = '' OR tool = sqlc.arg(tool))
ORDER BY id DESC
LIMIT sqlc.arg(max_rows);

-- name: PruneMCPCalls :execrows
DELETE FROM mcp_calls WHERE created_at < ?;

-- name: MCPCallAtRank :one
SELECT id FROM mcp_calls ORDER BY id DESC LIMIT 1 OFFSET ?;

-- name: PruneMCPCallsBefore :execrows
DELETE FROM mcp_calls WHERE id < ?;

-- name: CountPendingMCPPlans :one
SELECT count(*) FROM mcp_plans WHERE owner = ? AND status = 'pending' AND expires_at > ?;

-- name: GetPendingMCPPlanByTool :one
SELECT * FROM mcp_plans WHERE owner = ? AND tool = ? AND status = 'pending' AND expires_at > ?
ORDER BY created_at DESC LIMIT 1;

-- name: GrantMCPAccessRequests :execrows
UPDATE mcp_plans SET status = 'executed', decided_at = sqlc.arg(decided_at), decided_by = sqlc.arg(decided_by)
WHERE owner = sqlc.arg(owner) AND tool = sqlc.arg(tool) AND status = 'pending' AND expires_at > sqlc.arg(now);

-- name: ReleasePendingMCPPlans :execrows
UPDATE mcp_plans SET status = 'planned', expires_at = sqlc.arg(until)
WHERE owner = sqlc.arg(owner) AND status = 'pending' AND expires_at > sqlc.arg(now);

-- name: SaveMCPWindow :exec
INSERT INTO mcp_windows (id, owner, actor, opened_by, opened_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (owner) DO UPDATE SET id = excluded.id, actor = excluded.actor, opened_by = excluded.opened_by,
  opened_at = excluded.opened_at, expires_at = excluded.expires_at;

-- name: GetMCPWindow :one
SELECT * FROM mcp_windows WHERE owner = ? AND expires_at > ?;

-- name: ListMCPWindows :many
SELECT * FROM mcp_windows WHERE expires_at > ? ORDER BY expires_at DESC;

-- name: SetMCPWindowEnd :one
UPDATE mcp_windows SET expires_at = sqlc.arg(expires_at) WHERE id = sqlc.arg(id) AND expires_at > sqlc.arg(now) RETURNING *;

-- name: DeleteMCPWindow :one
DELETE FROM mcp_windows WHERE id = ? RETURNING *;

-- name: DeleteMCPWindows :execrows
DELETE FROM mcp_windows;

-- name: ExpireMCPWindows :execrows
DELETE FROM mcp_windows WHERE expires_at <= ?;

-- name: CountWaitingMCPPlans :one
SELECT count(*) FROM mcp_plans WHERE status = 'pending' AND expires_at > ?;

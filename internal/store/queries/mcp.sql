-- name: CreateMCPPlan :exec
INSERT INTO mcp_plans (id, tool, summary, owner, actor, method, path, args, args_hash, status, created_at, expires_at, target, preview)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetMCPPlan :one
SELECT * FROM mcp_plans WHERE id = ?;

-- name: CountActiveMCPPlans :one
SELECT count(*) FROM mcp_plans WHERE owner = ? AND status IN ('planned', 'pending', 'approved') AND expires_at > ?;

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
ORDER BY created_at DESC
LIMIT sqlc.arg(lim);

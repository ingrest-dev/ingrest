-- name: ListPgPairs :many
SELECT * FROM pg_pairs ORDER BY created_at, standby_instance;

-- name: GetPgPair :one
SELECT * FROM pg_pairs WHERE standby_instance = ?;

-- name: InsertPgPair :execrows
INSERT INTO pg_pairs (standby_instance, standby_node, primary_instance, primary_node, created_at, promoted_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (standby_instance) DO NOTHING;

-- name: SetPgPairPrimaryNode :exec
UPDATE pg_pairs SET primary_node = ? WHERE standby_instance = ?;

-- name: SetPgPairPromoted :exec
UPDATE pg_pairs SET promoted_at = @promoted_at
WHERE standby_instance = @standby_instance AND (promoted_at IS NULL OR promoted_at < @promoted_at OR promoted_at > @now);

-- name: DeleteUnpromotedPgPair :exec
DELETE FROM pg_pairs WHERE standby_instance = ? AND promoted_at IS NULL;

-- name: CreateJob :exec
INSERT INTO jobs (id, node_id, kind, target, lock_key, status, params, actor, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetJob :one
SELECT * FROM jobs WHERE id = ?;

-- name: ListJobs :many
SELECT * FROM jobs
WHERE id < sqlc.arg(before)
  AND (CAST(sqlc.arg(kind) AS TEXT) = '' OR kind = sqlc.arg(kind))
  AND (CAST(sqlc.arg(target) AS TEXT) = '' OR target = sqlc.arg(target))
  AND (CAST(sqlc.arg(status) AS TEXT) = '' OR status = sqlc.arg(status))
ORDER BY id DESC
LIMIT sqlc.arg(max_rows);

-- name: ListJobsByStatus :many
SELECT * FROM jobs WHERE status = ? ORDER BY id;

-- name: StartJob :execrows
UPDATE jobs SET status = 'running', started_at = ? WHERE id = ? AND status = 'queued';

-- name: FinishJob :exec
UPDATE jobs SET status = ?, result = ?, error = ?, progress = ?, finished_at = ? WHERE id = ?;

-- name: SetJobProgress :exec
UPDATE jobs SET progress = ? WHERE id = ?;

-- name: RequeueJob :exec
UPDATE jobs SET status = 'queued', started_at = NULL WHERE id = ?;

-- name: AppendJobLog :exec
INSERT INTO job_logs (job_id, seq, created_at, line) VALUES (?, ?, ?, ?);

-- name: ListJobLogs :many
SELECT * FROM job_logs WHERE job_id = ? AND seq > ? ORDER BY seq LIMIT ?;

-- name: MaxJobLogSeq :one
SELECT CAST(coalesce(max(seq), 0) AS INTEGER) FROM job_logs WHERE job_id = ?;

-- name: DeleteJobsBefore :exec
DELETE FROM jobs WHERE finished_at IS NOT NULL AND finished_at < ?;

-- name: CancelOpenJobs :exec
UPDATE jobs SET status = 'canceled', error = ?, finished_at = ? WHERE status IN ('queued', 'running');

-- name: CancelQueuedJob :execrows
UPDATE jobs SET status = 'canceled', error = ?, finished_at = ? WHERE id = ? AND status = 'queued';

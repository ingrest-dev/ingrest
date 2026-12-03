-- name: ListCronJobs :many
SELECT * FROM cron_jobs WHERE node_id = ? ORDER BY name;

-- name: GetCronJob :one
SELECT * FROM cron_jobs WHERE id = ?;

-- name: InsertCronJob :exec
INSERT INTO cron_jobs (id, node_id, name, spec, env, enabled, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateCronJob :exec
UPDATE cron_jobs SET name = ?, spec = ?, env = ?, enabled = ?, updated_at = ? WHERE id = ?;

-- name: SetCronJobEnabled :exec
UPDATE cron_jobs SET enabled = ?, updated_at = ? WHERE id = ?;

-- name: DeleteCronJob :exec
DELETE FROM cron_jobs WHERE id = ?;

-- name: InsertCronRun :exec
INSERT INTO cron_runs (id, job_id, trigger, actor, status, scheduled_at, started_at) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: InsertFinishedCronRun :exec
INSERT INTO cron_runs (id, job_id, trigger, actor, status, scheduled_at, started_at, finished_at, error) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: FinishCronRun :exec
UPDATE cron_runs SET status = ?, finished_at = ?, duration_ms = ?, exit_code = ?, output = ?, error = ? WHERE id = ?;

-- name: GetCronRun :one
SELECT * FROM cron_runs WHERE id = ?;

-- name: ListCronRuns :many
SELECT id, job_id, trigger, actor, status, scheduled_at, started_at, finished_at, duration_ms, exit_code, error FROM cron_runs WHERE job_id = ? ORDER BY id DESC LIMIT ?;

-- name: LastCronRun :one
SELECT id, job_id, trigger, actor, status, scheduled_at, started_at, finished_at, duration_ms, exit_code, error FROM cron_runs WHERE job_id = ? ORDER BY id DESC LIMIT 1;

-- name: PruneCronRuns :exec
DELETE FROM cron_runs WHERE cron_runs.job_id = sqlc.arg(job_id) AND cron_runs.id NOT IN (SELECT r.id FROM cron_runs r WHERE r.job_id = sqlc.arg(job_id) ORDER BY r.id DESC LIMIT sqlc.arg(keep));

-- name: FailRunningCronRuns :exec
UPDATE cron_runs SET status = 'failed', finished_at = ?, error = 'interrupted by a panel restart' WHERE status = 'running';

-- name: LastSettledCronRun :one
SELECT id, job_id, trigger, actor, status, scheduled_at, started_at, finished_at, duration_ms, exit_code, error FROM cron_runs
WHERE job_id = ? AND status NOT IN ('running', 'skipped', 'canceled') ORDER BY id DESC LIMIT 1;

-- name: AppendCronRunOutput :exec
UPDATE cron_runs SET output = output || ? WHERE id = ?;

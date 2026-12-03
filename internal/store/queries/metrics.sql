-- name: UpsertMetricPoint :exec
INSERT INTO metric_points (series, res, ts, avg, max) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (res, ts, series) DO UPDATE SET avg = excluded.avg, max = excluded.max;

-- name: MetricPoints :many
SELECT series, ts, avg, max FROM metric_points
WHERE res = @res AND ts >= @from_ts AND ts <= @to_ts AND series >= @prefix_from AND series < @prefix_to
ORDER BY series, ts;

-- name: RollupMetricPoints :exec
INSERT INTO metric_points (series, res, ts, avg, max)
SELECT p.series, @to_res, @bucket, avg(p.avg), max(p.max) FROM metric_points AS p
WHERE p.res = @from_res AND p.ts >= @bucket AND p.ts < @bucket_end
GROUP BY p.series
ON CONFLICT (res, ts, series) DO UPDATE SET avg = excluded.avg, max = excluded.max;

-- name: PruneMetricPoints :exec
DELETE FROM metric_points WHERE res = ? AND ts < ?;

-- name: LatestMetricTS :one
SELECT CAST(coalesce(max(ts), 0) AS INTEGER) FROM metric_points WHERE res = ?;

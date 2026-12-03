-- +goose Up

CREATE TABLE metric_points_new (
    series TEXT NOT NULL,
    res INTEGER NOT NULL,
    ts INTEGER NOT NULL,
    avg REAL NOT NULL,
    max REAL NOT NULL,
    PRIMARY KEY (res, ts, series)
) WITHOUT ROWID;

INSERT INTO metric_points_new (series, res, ts, avg, max)
SELECT series, res, ts, avg, max FROM metric_points;

DROP TABLE metric_points;

ALTER TABLE metric_points_new RENAME TO metric_points;

-- +goose Down

CREATE TABLE metric_points_old (
    series TEXT NOT NULL,
    res INTEGER NOT NULL,
    ts INTEGER NOT NULL,
    avg REAL NOT NULL,
    max REAL NOT NULL,
    PRIMARY KEY (series, res, ts)
) WITHOUT ROWID;

INSERT INTO metric_points_old (series, res, ts, avg, max)
SELECT series, res, ts, avg, max FROM metric_points;

DROP TABLE metric_points;

ALTER TABLE metric_points_old RENAME TO metric_points;

CREATE INDEX metric_points_res_ts ON metric_points (res, ts);

-- +goose Up

ALTER TABLE backup_runs ADD COLUMN reason TEXT NOT NULL DEFAULT '';

-- +goose Down

ALTER TABLE backup_runs DROP COLUMN reason;

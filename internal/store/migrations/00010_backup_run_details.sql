-- +goose Up

ALTER TABLE backup_runs ADD COLUMN details TEXT NOT NULL DEFAULT '';

-- +goose Down

ALTER TABLE backup_runs DROP COLUMN details;

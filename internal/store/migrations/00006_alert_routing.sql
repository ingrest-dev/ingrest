-- +goose Up

ALTER TABLE alert_channels ADD COLUMN min_severity TEXT NOT NULL DEFAULT 'none';
ALTER TABLE alert_rules ADD COLUMN channels_only INTEGER NOT NULL DEFAULT 0;

-- +goose Down

ALTER TABLE alert_rules DROP COLUMN channels_only;
ALTER TABLE alert_channels DROP COLUMN min_severity;

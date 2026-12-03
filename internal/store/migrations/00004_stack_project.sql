-- +goose Up

ALTER TABLE stacks ADD COLUMN project TEXT NOT NULL DEFAULT '';

-- +goose Down

ALTER TABLE stacks DROP COLUMN project;

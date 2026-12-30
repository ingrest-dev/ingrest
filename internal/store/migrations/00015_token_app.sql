-- +goose Up

ALTER TABLE api_tokens ADD COLUMN app TEXT NOT NULL DEFAULT '';

-- +goose Down

ALTER TABLE api_tokens DROP COLUMN app;

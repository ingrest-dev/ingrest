-- +goose Up

DELETE FROM sessions;

-- +goose Down

SELECT 1;

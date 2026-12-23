-- +goose Up

CREATE TABLE mcp_windows (
    id TEXT PRIMARY KEY,
    owner TEXT NOT NULL UNIQUE,
    actor TEXT NOT NULL,
    opened_by TEXT NOT NULL,
    opened_at DATETIME NOT NULL,
    expires_at DATETIME NOT NULL
);

-- +goose Down

DROP TABLE mcp_windows;

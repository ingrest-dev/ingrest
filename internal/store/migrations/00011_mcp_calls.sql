-- +goose Up

CREATE TABLE mcp_calls (
    id TEXT PRIMARY KEY,
    created_at DATETIME NOT NULL,
    actor TEXT NOT NULL,
    tool TEXT NOT NULL,
    node TEXT NOT NULL,
    status INTEGER NOT NULL,
    failed INTEGER NOT NULL,
    request_bytes INTEGER NOT NULL,
    response_bytes INTEGER NOT NULL,
    duration_ms INTEGER NOT NULL
);

CREATE INDEX mcp_calls_created ON mcp_calls (created_at);

CREATE INDEX mcp_calls_actor ON mcp_calls (actor, created_at);

-- +goose Down

DROP TABLE mcp_calls;

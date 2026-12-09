-- +goose Up

CREATE TABLE edge_bans (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    scope TEXT NOT NULL,
    cidr TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    count INTEGER NOT NULL DEFAULT 1,
    last_at DATETIME NOT NULL,
    expires_at DATETIME NOT NULL,
    created_at DATETIME NOT NULL,
    UNIQUE (node_id, scope, cidr)
);

-- +goose Down

DROP TABLE edge_bans;

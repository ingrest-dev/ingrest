-- +goose Up

CREATE TABLE pg_pairs (
    standby_instance TEXT PRIMARY KEY,
    standby_node TEXT NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    primary_instance TEXT NOT NULL,
    primary_node TEXT REFERENCES nodes (id) ON DELETE SET NULL,
    created_at DATETIME NOT NULL,
    promoted_at DATETIME
);

-- +goose Down

DROP TABLE pg_pairs;

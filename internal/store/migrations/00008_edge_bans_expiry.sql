-- +goose Up

CREATE INDEX edge_bans_expiry ON edge_bans (node_id, expires_at);

-- +goose Down

DROP INDEX edge_bans_expiry;

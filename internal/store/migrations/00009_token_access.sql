-- +goose Up

CREATE TABLE oauth_refresh_tokens (
    hash TEXT PRIMARY KEY,
    grant_id TEXT NOT NULL REFERENCES oauth_grants (id) ON DELETE CASCADE,
    created_at DATETIME NOT NULL,
    used_at DATETIME
);

CREATE INDEX oauth_refresh_tokens_grant ON oauth_refresh_tokens (grant_id, created_at);

INSERT INTO oauth_refresh_tokens (hash, grant_id, created_at, used_at)
SELECT refresh_hash, id, refreshed_at, NULL FROM oauth_grants;

INSERT OR IGNORE INTO oauth_refresh_tokens (hash, grant_id, created_at, used_at)
SELECT prev_refresh_hash, id, refreshed_at, refreshed_at FROM oauth_grants WHERE prev_refresh_hash != '';

DROP INDEX IF EXISTS oauth_grants_prev_refresh;

ALTER TABLE oauth_grants ADD COLUMN sources TEXT NOT NULL DEFAULT '[]';
ALTER TABLE oauth_grants ADD COLUMN blocked_sources TEXT NOT NULL DEFAULT '[]';
ALTER TABLE api_tokens ADD COLUMN blocked_sources TEXT NOT NULL DEFAULT '[]';

CREATE TABLE api_known (
    cred TEXT NOT NULL,
    net TEXT NOT NULL,
    asn INTEGER NOT NULL DEFAULT 0,
    first_seen_at DATETIME NOT NULL,
    last_seen_at DATETIME NOT NULL,
    PRIMARY KEY (cred, net)
);

CREATE INDEX api_known_asn ON api_known (cred, asn);

-- +goose Down

DROP TABLE api_known;
ALTER TABLE api_tokens DROP COLUMN blocked_sources;
ALTER TABLE oauth_grants DROP COLUMN blocked_sources;
ALTER TABLE oauth_grants DROP COLUMN sources;
CREATE INDEX IF NOT EXISTS oauth_grants_prev_refresh ON oauth_grants (prev_refresh_hash) WHERE prev_refresh_hash != '';
DROP TABLE oauth_refresh_tokens;

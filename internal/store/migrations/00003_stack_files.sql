-- +goose Up

ALTER TABLE stacks ADD COLUMN files TEXT NOT NULL DEFAULT '[]';
ALTER TABLE stacks ADD COLUMN env_files TEXT NOT NULL DEFAULT '[]';
ALTER TABLE stacks ADD COLUMN profiles TEXT NOT NULL DEFAULT '[]';
UPDATE stacks SET files = json_array(compose_file);

CREATE TABLE stack_version_files (
    version_id TEXT NOT NULL REFERENCES stack_versions (id) ON DELETE CASCADE,
    position INTEGER NOT NULL,
    path TEXT NOT NULL,
    kind TEXT NOT NULL,
    content TEXT NOT NULL,
    sealed BLOB,
    PRIMARY KEY (version_id, position)
);

INSERT INTO stack_version_files (version_id, position, path, kind, content, sealed)
SELECT v.id, 0, s.compose_file, 'compose', v.compose, NULL FROM stack_versions v JOIN stacks s ON s.id = v.stack_id;

INSERT INTO stack_version_files (version_id, position, path, kind, content, sealed)
SELECT v.id, 1, '.env', 'env', '', CASE WHEN length(v.env) > 0 THEN v.env END FROM stack_versions v;

ALTER TABLE stack_versions DROP COLUMN compose;
ALTER TABLE stack_versions DROP COLUMN env;
ALTER TABLE stacks DROP COLUMN compose_file;

-- +goose Down

ALTER TABLE stacks ADD COLUMN compose_file TEXT NOT NULL DEFAULT 'compose.yml';
UPDATE stacks SET compose_file = coalesce(files ->> '$[0]', 'compose.yml');
ALTER TABLE stack_versions ADD COLUMN compose TEXT NOT NULL DEFAULT '';
ALTER TABLE stack_versions ADD COLUMN env BLOB;
UPDATE stack_versions SET
    compose = coalesce((SELECT f.content FROM stack_version_files f WHERE f.version_id = stack_versions.id AND f.kind = 'compose' ORDER BY f.position LIMIT 1), ''),
    env = (SELECT f.sealed FROM stack_version_files f WHERE f.version_id = stack_versions.id AND f.kind = 'env' ORDER BY f.position LIMIT 1);
DROP TABLE stack_version_files;
ALTER TABLE stacks DROP COLUMN profiles;
ALTER TABLE stacks DROP COLUMN env_files;
ALTER TABLE stacks DROP COLUMN files;

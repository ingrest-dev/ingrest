CREATE TABLE part_config (id serial PRIMARY KEY, name text);
SELECT pg_catalog.pg_extension_config_dump('part_config', '');
SELECT pg_catalog.pg_extension_config_dump('part_config_id_seq', '');

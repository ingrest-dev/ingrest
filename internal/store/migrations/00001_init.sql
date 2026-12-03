-- +goose Up

PRAGMA user_version = 20261129;

CREATE TABLE nodes (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    created_at DATETIME NOT NULL,
    address TEXT NOT NULL DEFAULT '',
    fingerprint TEXT NOT NULL DEFAULT '',
    last_seen DATETIME
);

CREATE UNIQUE INDEX nodes_fingerprint ON nodes (fingerprint) WHERE fingerprint != '';

INSERT INTO nodes (id, name, created_at) VALUES ('local', 'local', datetime('now'));

CREATE TABLE settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    updated_at DATETIME NOT NULL
);

INSERT INTO settings (key, value, updated_at) VALUES ('systasks.paused', '["vulns.scan"]', datetime('now'));

CREATE TABLE admin (
    id TEXT PRIMARY KEY,
    singleton INTEGER NOT NULL DEFAULT 1 UNIQUE CHECK (singleton = 1),
    username TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    totp_secret BLOB,
    totp_enabled BOOLEAN NOT NULL DEFAULT 0,
    totp_last_step INTEGER NOT NULL DEFAULT 0,
    webauthn_user_id BLOB NOT NULL,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL
);

CREATE TABLE recovery_codes (
    id TEXT PRIMARY KEY,
    code_hash BLOB NOT NULL UNIQUE,
    used_at DATETIME,
    created_at DATETIME NOT NULL
);

CREATE TABLE webauthn_credentials (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    credential_id BLOB NOT NULL UNIQUE,
    data BLOB NOT NULL,
    created_at DATETIME NOT NULL,
    last_used_at DATETIME
);

CREATE TABLE sessions (
    id TEXT PRIMARY KEY,
    token_hash BLOB NOT NULL UNIQUE,
    csrf_token TEXT NOT NULL,
    ip TEXT NOT NULL,
    user_agent TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    last_seen_at DATETIME NOT NULL,
    expires_at DATETIME NOT NULL,
    sudo_until DATETIME
);

CREATE INDEX sessions_expires_at ON sessions (expires_at);

CREATE TABLE api_tokens (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    prefix TEXT NOT NULL,
    token_hash BLOB NOT NULL UNIQUE,
    scopes TEXT NOT NULL,
    allowed_cidrs TEXT NOT NULL,
    expires_at DATETIME,
    last_used_at DATETIME,
    last_used_ip TEXT,
    created_at DATETIME NOT NULL,
    grant_id TEXT REFERENCES oauth_grants (id) ON DELETE CASCADE
);

CREATE INDEX api_tokens_grant ON api_tokens (grant_id) WHERE grant_id IS NOT NULL;

CREATE TABLE known_ips (
    ip TEXT PRIMARY KEY,
    first_seen_at DATETIME NOT NULL,
    last_seen_at DATETIME NOT NULL
);

CREATE TABLE audit_log (
    id TEXT PRIMARY KEY,
    created_at DATETIME NOT NULL,
    source TEXT NOT NULL,
    actor TEXT NOT NULL,
    ip TEXT NOT NULL,
    operation TEXT NOT NULL,
    target TEXT NOT NULL,
    status INTEGER NOT NULL,
    details TEXT NOT NULL,
    prev_hash TEXT NOT NULL DEFAULT '',
    hash TEXT NOT NULL DEFAULT ''
);

CREATE INDEX audit_log_created_at ON audit_log (created_at);

CREATE TABLE jobs (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    kind TEXT NOT NULL,
    target TEXT NOT NULL,
    lock_key TEXT NOT NULL,
    status TEXT NOT NULL,
    params TEXT NOT NULL,
    result TEXT NOT NULL DEFAULT '{}',
    error TEXT NOT NULL DEFAULT '',
    progress INTEGER NOT NULL DEFAULT 0,
    actor TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    started_at DATETIME,
    finished_at DATETIME
);

CREATE INDEX jobs_status ON jobs (status);

CREATE INDEX jobs_target ON jobs (target);

CREATE TABLE job_logs (
    job_id TEXT NOT NULL REFERENCES jobs (id) ON DELETE CASCADE,
    seq INTEGER NOT NULL,
    created_at DATETIME NOT NULL,
    line TEXT NOT NULL,
    PRIMARY KEY (job_id, seq)
);

CREATE TABLE registries (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL UNIQUE,
    host TEXT NOT NULL,
    username TEXT NOT NULL,
    password BLOB,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL
);

CREATE TABLE sites (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL,
    type TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    spec TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    UNIQUE (node_id, name)
);

CREATE TABLE config_versions (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    created_at DATETIME NOT NULL,
    actor TEXT NOT NULL,
    message TEXT NOT NULL,
    status TEXT NOT NULL,
    hash TEXT NOT NULL,
    diff TEXT NOT NULL,
    files TEXT NOT NULL,
    snapshot TEXT NOT NULL
);

CREATE TABLE acme_accounts (
    id TEXT PRIMARY KEY,
    directory_url TEXT NOT NULL,
    email TEXT NOT NULL,
    private_key BLOB NOT NULL,
    registration TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    UNIQUE (directory_url, email)
);

CREATE TABLE dns_credentials (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    provider TEXT NOT NULL,
    secrets BLOB NOT NULL,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    zones TEXT NOT NULL DEFAULT '[]'
);

CREATE TABLE certificates (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL,
    source TEXT NOT NULL,
    spec TEXT NOT NULL,
    status TEXT NOT NULL,
    subjects TEXT NOT NULL DEFAULT '[]',
    issuer TEXT NOT NULL DEFAULT '',
    serial TEXT NOT NULL DEFAULT '',
    not_before DATETIME,
    not_after DATETIME,
    renew_at DATETIME,
    ari_checked_at DATETIME,
    last_attempt_at DATETIME,
    failures INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    UNIQUE (node_id, name)
);

CREATE TABLE firewall_state (
    node_id TEXT PRIMARY KEY REFERENCES nodes (id),
    confirmed TEXT NOT NULL,
    pending TEXT,
    deadline DATETIME,
    updated_at DATETIME NOT NULL
);

CREATE TABLE firewall_entries (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    set_name TEXT NOT NULL,
    cidr TEXT NOT NULL,
    comment TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL,
    expires_at DATETIME,
    created_at DATETIME NOT NULL,
    UNIQUE (node_id, set_name, cidr)
);

CREATE TABLE shield_events (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    at DATETIME NOT NULL,
    source TEXT NOT NULL,
    action TEXT NOT NULL,
    log_only BOOLEAN NOT NULL DEFAULT 0,
    rule_id TEXT NOT NULL DEFAULT '',
    ip TEXT NOT NULL,
    country TEXT NOT NULL DEFAULT '',
    asn INTEGER NOT NULL DEFAULT 0,
    site TEXT NOT NULL DEFAULT '',
    host TEXT NOT NULL DEFAULT '',
    method TEXT NOT NULL DEFAULT '',
    uri TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0,
    detail TEXT NOT NULL DEFAULT '',
    ja4 TEXT NOT NULL DEFAULT ''
);

CREATE INDEX shield_events_node_at ON shield_events (node_id, at);

CREATE INDEX shield_events_ip ON shield_events (ip, at);

CREATE TABLE shield_stats (
    node_id TEXT NOT NULL REFERENCES nodes (id),
    bucket DATETIME NOT NULL,
    requests INTEGER NOT NULL DEFAULT 0,
    blocked INTEGER NOT NULL DEFAULT 0,
    limited INTEGER NOT NULL DEFAULT 0,
    logged INTEGER NOT NULL DEFAULT 0,
    challenged INTEGER NOT NULL DEFAULT 0,
    passed INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (node_id, bucket)
);

CREATE TABLE shield_rule_hits (
    node_id TEXT NOT NULL REFERENCES nodes (id),
    rule_id TEXT NOT NULL,
    bucket DATETIME NOT NULL,
    hits INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (node_id, rule_id, bucket)
);

CREATE TABLE container_specs (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    runtime TEXT NOT NULL,
    name TEXT NOT NULL,
    spec TEXT NOT NULL,
    secrets BLOB,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    UNIQUE (node_id, runtime, name)
);

CREATE TABLE stacks (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL,
    runtime TEXT NOT NULL,
    dir TEXT NOT NULL,
    compose_file TEXT NOT NULL,
    source TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    UNIQUE (node_id, name)
);

CREATE TABLE stack_versions (
    id TEXT PRIMARY KEY,
    stack_id TEXT NOT NULL REFERENCES stacks (id) ON DELETE CASCADE,
    compose TEXT NOT NULL,
    env BLOB,
    actor TEXT NOT NULL,
    note TEXT NOT NULL,
    status TEXT NOT NULL,
    created_at DATETIME NOT NULL
);

CREATE INDEX stack_versions_stack ON stack_versions (stack_id, created_at);

CREATE TABLE image_checks (
    node_id TEXT NOT NULL REFERENCES nodes (id),
    runtime TEXT NOT NULL,
    image TEXT NOT NULL,
    remote_digest TEXT NOT NULL,
    error TEXT NOT NULL,
    checked_at DATETIME NOT NULL,
    newer_tags TEXT NOT NULL DEFAULT '',
    tags_error TEXT NOT NULL DEFAULT '',
    security_candidate TEXT NOT NULL DEFAULT '',
    security_tag TEXT NOT NULL DEFAULT '',
    security_fixes INTEGER NOT NULL DEFAULT 0,
    security_error TEXT NOT NULL DEFAULT '',
    security_checked_at DATETIME,
    security_image TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (node_id, runtime, image)
);

CREATE TABLE update_policies (
    node_id TEXT NOT NULL REFERENCES nodes (id),
    runtime TEXT NOT NULL,
    name TEXT NOT NULL,
    policy TEXT NOT NULL,
    updated_at DATETIME NOT NULL,
    follow TEXT NOT NULL DEFAULT 'digest',
    PRIMARY KEY (node_id, runtime, name)
);

CREATE TABLE app_keys (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    public_key TEXT NOT NULL,
    private_key BLOB NOT NULL,
    created_at DATETIME NOT NULL
);

CREATE TABLE apps (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL,
    spec TEXT NOT NULL,
    env BLOB,
    token BLOB,
    key_id TEXT REFERENCES app_keys (id),
    host_key TEXT NOT NULL DEFAULT '',
    webhook_secret BLOB NOT NULL,
    paused INTEGER NOT NULL DEFAULT 0,
    site_id TEXT NOT NULL DEFAULT '',
    current_release TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    parent_id TEXT NOT NULL DEFAULT '',
    preview_number INTEGER NOT NULL DEFAULT 0,
    preview TEXT NOT NULL DEFAULT '',
    preview_password BLOB,
    UNIQUE (node_id, name)
);

CREATE TABLE app_releases (
    id TEXT PRIMARY KEY,
    app_id TEXT NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
    seq INTEGER NOT NULL,
    trigger TEXT NOT NULL,
    actor TEXT NOT NULL,
    ref TEXT NOT NULL,
    commit_sha TEXT NOT NULL DEFAULT '',
    message TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    builder TEXT NOT NULL DEFAULT '',
    image TEXT NOT NULL DEFAULT '',
    path TEXT NOT NULL DEFAULT '',
    container TEXT NOT NULL DEFAULT '',
    address TEXT NOT NULL DEFAULT '',
    source_release TEXT NOT NULL DEFAULT '',
    pruned INTEGER NOT NULL DEFAULT 0,
    job_id TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    started_at DATETIME,
    finished_at DATETIME,
    source_tree TEXT NOT NULL DEFAULT '',
    UNIQUE (app_id, seq)
);

CREATE INDEX app_releases_app ON app_releases (app_id, seq);

CREATE TABLE cron_jobs (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL,
    spec TEXT NOT NULL,
    env BLOB,
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    UNIQUE (node_id, name)
);

CREATE TABLE cron_runs (
    id TEXT PRIMARY KEY,
    job_id TEXT NOT NULL REFERENCES cron_jobs (id) ON DELETE CASCADE,
    trigger TEXT NOT NULL,
    actor TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    scheduled_at DATETIME,
    started_at DATETIME NOT NULL,
    finished_at DATETIME,
    duration_ms INTEGER NOT NULL DEFAULT 0,
    exit_code INTEGER,
    output TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT ''
);

CREATE INDEX cron_runs_job ON cron_runs (job_id, id);

CREATE TABLE pg_instances (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL,
    kind TEXT NOT NULL,
    major INTEGER NOT NULL DEFAULT 0,
    image TEXT NOT NULL DEFAULT '',
    runtime TEXT NOT NULL DEFAULT '',
    host TEXT NOT NULL,
    port INTEGER NOT NULL,
    username TEXT NOT NULL,
    password BLOB NOT NULL,
    sslmode TEXT NOT NULL DEFAULT 'disable',
    dbname TEXT NOT NULL DEFAULT 'postgres',
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    prev_major INTEGER NOT NULL DEFAULT 0,
    prev_image TEXT NOT NULL DEFAULT '',
    prev_volume TEXT NOT NULL DEFAULT '',
    intent TEXT NOT NULL DEFAULT '',
    prev_at TEXT NOT NULL DEFAULT '',
    UNIQUE (node_id, name)
);

CREATE TABLE pg_secrets (
    instance_id TEXT NOT NULL REFERENCES pg_instances (id) ON DELETE CASCADE,
    role TEXT NOT NULL,
    password BLOB NOT NULL,
    rotated_at DATETIME NOT NULL,
    PRIMARY KEY (instance_id, role)
);

CREATE TABLE pg_dumps (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES pg_instances (id) ON DELETE CASCADE,
    database TEXT NOT NULL,
    format TEXT NOT NULL,
    file TEXT NOT NULL,
    size INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    job_id TEXT NOT NULL DEFAULT '',
    actor TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    finished_at DATETIME
);

CREATE INDEX pg_dumps_instance ON pg_dumps (instance_id, database, id);

CREATE TABLE backup_storages (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL,
    kind TEXT NOT NULL,
    config TEXT NOT NULL,
    secret BLOB,
    checked_at DATETIME,
    check_error TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    status TEXT,
    state BLOB,
    UNIQUE (node_id, name)
);

CREATE TABLE backup_sets (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL,
    spec TEXT NOT NULL,
    password BLOB NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    UNIQUE (node_id, name)
);

CREATE TABLE backup_repos (
    set_id TEXT NOT NULL REFERENCES backup_sets (id) ON DELETE CASCADE,
    storage_id TEXT NOT NULL REFERENCES backup_storages (id),
    initialized_at DATETIME NOT NULL,
    snapshots INTEGER NOT NULL DEFAULT 0,
    size INTEGER NOT NULL DEFAULT 0,
    raw_size INTEGER NOT NULL DEFAULT 0,
    checked_at DATETIME,
    check_error TEXT NOT NULL DEFAULT '',
    verified_snapshot TEXT NOT NULL DEFAULT '',
    verified_at DATETIME,
    PRIMARY KEY (set_id, storage_id)
);

CREATE TABLE backup_runs (
    id TEXT PRIMARY KEY,
    set_id TEXT NOT NULL REFERENCES backup_sets (id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    trigger TEXT NOT NULL,
    actor TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    job_id TEXT NOT NULL DEFAULT '',
    snapshot TEXT NOT NULL DEFAULT '',
    added INTEGER NOT NULL DEFAULT 0,
    total INTEGER NOT NULL DEFAULT 0,
    files INTEGER NOT NULL DEFAULT 0,
    warnings TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    started_at DATETIME NOT NULL,
    finished_at DATETIME,
    duration_ms INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX backup_runs_set ON backup_runs (set_id, id);

CREATE TABLE metric_points (
    series TEXT NOT NULL,
    res INTEGER NOT NULL,
    ts INTEGER NOT NULL,
    avg REAL NOT NULL,
    max REAL NOT NULL,
    PRIMARY KEY (series, res, ts)
) WITHOUT ROWID;

CREATE INDEX metric_points_res_ts ON metric_points (res, ts);

CREATE TABLE alert_channels (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL,
    kind TEXT NOT NULL,
    config TEXT NOT NULL,
    secret BLOB,
    enabled INTEGER NOT NULL DEFAULT 1,
    last_sent_at DATETIME,
    last_error TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    UNIQUE (node_id, name)
);

CREATE TABLE alert_rules (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL,
    kind TEXT NOT NULL,
    params TEXT NOT NULL,
    severity TEXT NOT NULL,
    channels TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL
);

CREATE TABLE alert_incidents (
    id TEXT PRIMARY KEY,
    rule_id TEXT NOT NULL REFERENCES alert_rules (id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    severity TEXT NOT NULL,
    title TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT '',
    link TEXT NOT NULL DEFAULT '',
    value REAL,
    status TEXT NOT NULL,
    started_at DATETIME NOT NULL,
    resolved_at DATETIME,
    acked_at DATETIME,
    acked_by TEXT NOT NULL DEFAULT '',
    muted_until DATETIME,
    notified_at DATETIME,
    notifications INTEGER NOT NULL DEFAULT 0,
    digest INTEGER NOT NULL DEFAULT 0,
    ai TEXT NOT NULL DEFAULT ''
);

CREATE INDEX alert_incidents_status ON alert_incidents (status, started_at);

CREATE UNIQUE INDEX alert_incidents_firing ON alert_incidents (rule_id, key) WHERE status = 'firing';

CREATE TABLE site_stats (
    site TEXT NOT NULL,
    hour INTEGER NOT NULL,
    requests INTEGER NOT NULL,
    s2xx INTEGER NOT NULL,
    s3xx INTEGER NOT NULL,
    s4xx INTEGER NOT NULL,
    s5xx INTEGER NOT NULL,
    bytes INTEGER NOT NULL,
    blocked INTEGER NOT NULL,
    bots INTEGER NOT NULL,
    cache_hits INTEGER NOT NULL,
    cache_lookups INTEGER NOT NULL,
    latency TEXT NOT NULL,
    blocked_bots INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (site, hour)
) WITHOUT ROWID;

CREATE INDEX site_stats_hour ON site_stats (hour);

CREATE TABLE site_visitors (
    site TEXT NOT NULL,
    day INTEGER NOT NULL,
    sketch BLOB NOT NULL,
    count INTEGER NOT NULL,
    PRIMARY KEY (site, day)
) WITHOUT ROWID;

CREATE TABLE site_tops (
    site TEXT NOT NULL,
    day INTEGER NOT NULL,
    kind TEXT NOT NULL,
    key TEXT NOT NULL,
    count INTEGER NOT NULL,
    PRIMARY KEY (site, day, kind, key)
) WITHOUT ROWID;

CREATE INDEX site_tops_day ON site_tops (day);

CREATE TABLE processes (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL,
    spec TEXT NOT NULL,
    env BLOB,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    UNIQUE (node_id, name)
);

CREATE UNIQUE INDEX apps_preview ON apps (parent_id, preview_number) WHERE parent_id != '';

CREATE TABLE library_catalogs (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL,
    url TEXT NOT NULL,
    branch TEXT NOT NULL DEFAULT '',
    public_key TEXT NOT NULL,
    commit_sha TEXT NOT NULL DEFAULT '',
    synced_at DATETIME,
    error TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    UNIQUE (node_id, url)
);

CREATE TABLE library_apps (
    catalog_id TEXT NOT NULL,
    slug TEXT NOT NULL,
    version TEXT NOT NULL,
    manifest TEXT NOT NULL,
    updated_at DATETIME NOT NULL,
    PRIMARY KEY (catalog_id, slug)
);

CREATE TABLE library_installs (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    name TEXT NOT NULL,
    catalog_id TEXT NOT NULL,
    slug TEXT NOT NULL,
    version TEXT NOT NULL,
    manifest TEXT NOT NULL,
    prev_manifest TEXT NOT NULL DEFAULT '',
    params BLOB,
    domain TEXT NOT NULL DEFAULT '',
    port INTEGER NOT NULL DEFAULT 0,
    runtime TEXT NOT NULL DEFAULT '',
    stack_id TEXT NOT NULL DEFAULT '',
    site_id TEXT NOT NULL DEFAULT '',
    pg_instance TEXT NOT NULL DEFAULT '',
    pg_database TEXT NOT NULL DEFAULT '',
    backup_set TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    error TEXT NOT NULL DEFAULT '',
    job_id TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    pg_pooled INTEGER NOT NULL DEFAULT 0,
    UNIQUE (node_id, name)
);

CREATE TABLE pg_pitr (
    instance_id TEXT PRIMARY KEY REFERENCES pg_instances (id) ON DELETE CASCADE,
    storage_id TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 0,
    schedule TEXT NOT NULL,
    keep_full INTEGER NOT NULL,
    key BLOB NOT NULL,
    previous TEXT NOT NULL DEFAULT '',
    last_backup_at DATETIME,
    last_error TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    applied_enabled INTEGER NOT NULL DEFAULT 0,
    applied_storage TEXT NOT NULL DEFAULT '',
    abandoned TEXT NOT NULL DEFAULT '[]',
    compression TEXT NOT NULL DEFAULT 'lz4',
    archive_timeout INTEGER NOT NULL DEFAULT 60
);

CREATE TABLE rootless_users (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    username TEXT NOT NULL,
    uid INTEGER NOT NULL,
    created INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL,
    UNIQUE (node_id, username)
);

CREATE TABLE agent_controllers (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    fingerprint TEXT NOT NULL UNIQUE,
    address TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    last_seen DATETIME
);

CREATE TABLE agent_join_codes (
    secret_hash TEXT PRIMARY KEY,
    expires_at DATETIME NOT NULL,
    node_name TEXT NOT NULL DEFAULT '',
    node_id TEXT NOT NULL DEFAULT ''
);

CREATE TABLE mcp_plans (
    id TEXT PRIMARY KEY,
    tool TEXT NOT NULL,
    summary TEXT NOT NULL DEFAULT '',
    owner TEXT NOT NULL,
    actor TEXT NOT NULL,
    method TEXT NOT NULL,
    path TEXT NOT NULL,
    args BLOB NOT NULL,
    args_hash TEXT NOT NULL,
    status TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    expires_at DATETIME NOT NULL,
    decided_at DATETIME,
    decided_by TEXT NOT NULL DEFAULT '',
    result INTEGER NOT NULL DEFAULT 0,
    target TEXT NOT NULL DEFAULT '',
    preview BLOB
);

CREATE INDEX mcp_plans_status ON mcp_plans (status, expires_at);

CREATE INDEX mcp_plans_created ON mcp_plans (created_at);

CREATE TABLE idempotency_keys (
    owner TEXT NOT NULL,
    key TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    status INTEGER NOT NULL DEFAULT 0,
    content_type TEXT NOT NULL DEFAULT '',
    location TEXT NOT NULL DEFAULT '',
    body BLOB,
    created_at DATETIME NOT NULL,
    PRIMARY KEY (owner, key)
);

CREATE INDEX idempotency_keys_created ON idempotency_keys (created_at);

CREATE TABLE oauth_clients (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    redirect_uris TEXT NOT NULL,
    created_at DATETIME NOT NULL
);

CREATE TABLE oauth_grants (
    id TEXT PRIMARY KEY,
    client_id TEXT NOT NULL REFERENCES oauth_clients (id) ON DELETE CASCADE,
    actor TEXT NOT NULL,
    scopes TEXT NOT NULL,
    refresh_hash TEXT NOT NULL UNIQUE,
    token_id TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    refreshed_at DATETIME NOT NULL,
    expires_at DATETIME NOT NULL,
    prev_refresh_hash TEXT NOT NULL DEFAULT ''
);

CREATE TABLE alert_reads (
    actor TEXT NOT NULL,
    incident_id TEXT NOT NULL REFERENCES alert_incidents (id) ON DELETE CASCADE,
    read_at DATETIME NOT NULL,
    PRIMARY KEY (actor, incident_id)
);

CREATE TABLE firewall_counters (
    node_id TEXT NOT NULL REFERENCES nodes (id),
    rule_key TEXT NOT NULL,
    bucket DATETIME NOT NULL,
    packets INTEGER NOT NULL DEFAULT 0,
    bytes INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (node_id, rule_key, bucket)
);

CREATE TABLE firewall_bans (
    node_id TEXT NOT NULL REFERENCES nodes (id),
    ip TEXT NOT NULL,
    count INTEGER NOT NULL,
    last_at DATETIME NOT NULL,
    PRIMARY KEY (node_id, ip)
);

CREATE TABLE trusted_devices (
    id TEXT PRIMARY KEY,
    token_hash BLOB NOT NULL UNIQUE,
    ip TEXT NOT NULL,
    user_agent TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    last_used_at DATETIME NOT NULL,
    expires_at DATETIME NOT NULL
);

CREATE INDEX trusted_devices_expires_at ON trusted_devices (expires_at);

CREATE TABLE vuln_targets (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    key TEXT NOT NULL,
    kind TEXT NOT NULL,
    name TEXT NOT NULL,
    runtime TEXT NOT NULL DEFAULT '',
    image TEXT NOT NULL DEFAULT '',
    image_id TEXT NOT NULL DEFAULT '',
    path TEXT NOT NULL DEFAULT '',
    os TEXT NOT NULL DEFAULT '',
    sites TEXT NOT NULL DEFAULT '[]',
    packages INTEGER NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT '',
    gone INTEGER NOT NULL DEFAULT 0,
    scanned_at DATETIME,
    created_at DATETIME NOT NULL,
    exposed INTEGER NOT NULL DEFAULT 0,
    fingerprint TEXT NOT NULL DEFAULT '',
    inputs TEXT NOT NULL DEFAULT '[]',
    UNIQUE (node_id, key)
);

CREATE TABLE vuln_findings (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    target_id TEXT NOT NULL REFERENCES vuln_targets (id) ON DELETE CASCADE,
    vuln_id TEXT NOT NULL,
    source TEXT NOT NULL DEFAULT 'trivy',
    pkg TEXT NOT NULL,
    version TEXT NOT NULL,
    pkg_path TEXT NOT NULL DEFAULT '',
    ecosystem TEXT NOT NULL DEFAULT '',
    class TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL DEFAULT '',
    dev INTEGER NOT NULL DEFAULT 0,
    direct INTEGER NOT NULL DEFAULT 0,
    severity TEXT NOT NULL,
    cvss REAL NOT NULL DEFAULT 0,
    cvss_vector TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    fixed_version TEXT NOT NULL DEFAULT '',
    url TEXT NOT NULL DEFAULT '',
    published DATETIME,
    status TEXT NOT NULL,
    first_seen DATETIME NOT NULL,
    last_seen DATETIME NOT NULL,
    fixed_at DATETIME,
    UNIQUE (target_id, vuln_id, pkg, version, pkg_path)
);

CREATE INDEX vuln_findings_node_status ON vuln_findings (node_id, status);

CREATE INDEX vuln_findings_vuln ON vuln_findings (node_id, vuln_id);

CREATE TABLE vuln_ignores (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    vuln_id TEXT NOT NULL,
    pkg TEXT NOT NULL DEFAULT '',
    target_id TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL,
    expires_at DATETIME,
    actor TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL
);

CREATE INDEX vuln_ignores_node ON vuln_ignores (node_id, vuln_id);

CREATE TABLE vuln_responses (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    kind TEXT NOT NULL,
    subject TEXT NOT NULL,
    subject_id TEXT NOT NULL DEFAULT '',
    subject_name TEXT NOT NULL,
    policy_id TEXT NOT NULL DEFAULT '',
    policy_name TEXT NOT NULL DEFAULT '',
    vulns TEXT NOT NULL DEFAULT '[]',
    state TEXT NOT NULL,
    due_at DATETIME,
    prev_maintenance INTEGER NOT NULL DEFAULT 0,
    auto_restore INTEGER NOT NULL DEFAULT 0,
    note TEXT NOT NULL DEFAULT '',
    ai TEXT NOT NULL DEFAULT '',
    actor TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    acted_at DATETIME,
    closed_at DATETIME
);

CREATE INDEX vuln_responses_node_state ON vuln_responses (node_id, state);

CREATE INDEX vuln_responses_subject ON vuln_responses (node_id, kind, subject);

CREATE INDEX oauth_grants_prev_refresh ON oauth_grants (prev_refresh_hash) WHERE prev_refresh_hash != '';

CREATE TABLE site_files (
    site_id TEXT PRIMARY KEY REFERENCES sites (id) ON DELETE CASCADE,
    conf TEXT NOT NULL,
    base TEXT NOT NULL,
    gen TEXT NOT NULL,
    gen_from TEXT NOT NULL DEFAULT ''
);

CREATE TABLE egress_destinations (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL,
    workload TEXT NOT NULL,
    binary TEXT NOT NULL DEFAULT '',
    host TEXT NOT NULL DEFAULT '',
    uncertain INTEGER NOT NULL DEFAULT 0,
    ip TEXT NOT NULL,
    port INTEGER NOT NULL,
    proto TEXT NOT NULL,
    asn INTEGER NOT NULL DEFAULT 0,
    org TEXT NOT NULL DEFAULT '',
    country TEXT NOT NULL DEFAULT '',
    category TEXT NOT NULL DEFAULT '',
    conns INTEGER NOT NULL DEFAULT 0,
    first_seen TIMESTAMP NOT NULL,
    last_seen TIMESTAMP NOT NULL,
    UNIQUE (node_id, workload, binary, ip, port, proto)
);

CREATE INDEX egress_destinations_seen ON egress_destinations (node_id, last_seen);

CREATE TABLE egress_stats (
    node_id TEXT NOT NULL,
    workload TEXT NOT NULL,
    hour TIMESTAMP NOT NULL,
    conns INTEGER NOT NULL DEFAULT 0,
    queries INTEGER NOT NULL DEFAULT 0,
    nxdomain INTEGER NOT NULL DEFAULT 0,
    servfail INTEGER NOT NULL DEFAULT 0,
    blocked INTEGER NOT NULL DEFAULT 0,
    cached INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (node_id, workload, hour)
);

CREATE TABLE dns_names (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL,
    workload TEXT NOT NULL,
    name TEXT NOT NULL,
    category TEXT NOT NULL DEFAULT '',
    queries INTEGER NOT NULL DEFAULT 0,
    nxdomain INTEGER NOT NULL DEFAULT 0,
    servfail INTEGER NOT NULL DEFAULT 0,
    blocked INTEGER NOT NULL DEFAULT 0,
    cached INTEGER NOT NULL DEFAULT 0,
    latency_us INTEGER NOT NULL DEFAULT 0,
    first_seen TIMESTAMP NOT NULL,
    last_seen TIMESTAMP NOT NULL,
    UNIQUE (node_id, workload, name)
);

CREATE INDEX dns_names_seen ON dns_names (node_id, last_seen);

CREATE TABLE egress_rules (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL,
    workload TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL,
    action TEXT NOT NULL,
    answers TEXT NOT NULL DEFAULT '[]',
    note TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL
);

CREATE TABLE egress_policies (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL,
    workload TEXT NOT NULL,
    mode TEXT NOT NULL,
    domains TEXT NOT NULL DEFAULT '[]',
    cidrs TEXT NOT NULL DEFAULT '[]',
    updated_at TIMESTAMP NOT NULL,
    UNIQUE (node_id, workload)
);

CREATE TABLE container_swaps (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    runtime TEXT NOT NULL,
    name TEXT NOT NULL,
    new_name TEXT NOT NULL,
    old_id TEXT NOT NULL,
    was_running INTEGER NOT NULL,
    phase TEXT NOT NULL,
    spec_id TEXT NOT NULL DEFAULT '',
    spec TEXT NOT NULL DEFAULT '',
    secrets BLOB,
    created_at DATETIME NOT NULL
);

CREATE TABLE pg_poolers (
    instance_id TEXT PRIMARY KEY REFERENCES pg_instances (id) ON DELETE CASCADE,
    port INTEGER NOT NULL,
    image TEXT NOT NULL,
    password BLOB NOT NULL,
    settings TEXT NOT NULL DEFAULT '{}',
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL
);

CREATE TABLE hook_deliveries (
    id TEXT PRIMARY KEY,
    app_id TEXT REFERENCES apps (id) ON DELETE CASCADE,
    stack_id TEXT REFERENCES stacks (id) ON DELETE CASCADE,
    at DATETIME NOT NULL,
    source TEXT NOT NULL,
    event TEXT NOT NULL,
    delivery TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    code INTEGER NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    release_id TEXT NOT NULL DEFAULT '',
    job_id TEXT NOT NULL DEFAULT '',
    ip TEXT NOT NULL DEFAULT '',
    duration_ms INTEGER NOT NULL DEFAULT 0,
    CHECK ((app_id IS NULL) <> (stack_id IS NULL))
);

CREATE INDEX hook_deliveries_app ON hook_deliveries (app_id, id);

CREATE INDEX hook_deliveries_stack ON hook_deliveries (stack_id, id);

CREATE TABLE site_hint_hidden (
    site_id TEXT NOT NULL REFERENCES sites (id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    hidden_at DATETIME NOT NULL,
    PRIMARY KEY (site_id, key)
);

CREATE TABLE terminal_users (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    username TEXT NOT NULL,
    uid INTEGER NOT NULL,
    shell TEXT NOT NULL DEFAULT '',
    sudo INTEGER NOT NULL DEFAULT 0,
    created INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL,
    UNIQUE (node_id, username)
);

CREATE TABLE pg_repl_endpoints (
    instance_id TEXT PRIMARY KEY REFERENCES pg_instances (id) ON DELETE CASCADE,
    advertise TEXT NOT NULL,
    port INTEGER NOT NULL UNIQUE,
    slot_keep_mb INTEGER NOT NULL,
    ca_cert TEXT NOT NULL,
    ca_key BLOB NOT NULL,
    server_cert TEXT NOT NULL,
    server_key BLOB NOT NULL,
    removing INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL
);

CREATE TABLE pg_replicas (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES pg_instances (id) ON DELETE CASCADE,
    replica_instance TEXT NOT NULL,
    label TEXT NOT NULL,
    role TEXT NOT NULL,
    sources TEXT NOT NULL,
    cert_fp TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    UNIQUE (instance_id, replica_instance),
    UNIQUE (instance_id, role)
);

CREATE TABLE pg_standbys (
    instance_id TEXT PRIMARY KEY REFERENCES pg_instances (id) ON DELETE CASCADE,
    primary_instance TEXT NOT NULL,
    primary_label TEXT NOT NULL,
    host TEXT NOT NULL,
    port INTEGER NOT NULL,
    role TEXT NOT NULL,
    ca_cert TEXT NOT NULL DEFAULT '',
    client_cert TEXT NOT NULL DEFAULT '',
    client_key BLOB NOT NULL,
    params TEXT NOT NULL DEFAULT '{}',
    state TEXT NOT NULL,
    error TEXT NOT NULL DEFAULT '',
    promoted_at DATETIME,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL
);

CREATE TABLE guard_findings (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    rule TEXT NOT NULL,
    severity TEXT NOT NULL,
    workload TEXT NOT NULL,
    binary TEXT NOT NULL,
    args TEXT NOT NULL DEFAULT '',
    parent TEXT NOT NULL DEFAULT '',
    chain TEXT NOT NULL DEFAULT '[]',
    target TEXT NOT NULL DEFAULT '',
    uid INTEGER NOT NULL DEFAULT 0,
    count INTEGER NOT NULL DEFAULT 1,
    first_seen TIMESTAMP NOT NULL,
    last_seen TIMESTAMP NOT NULL,
    UNIQUE (node_id, fingerprint)
);

CREATE INDEX guard_findings_seen ON guard_findings (node_id, last_seen);

CREATE TABLE crashes (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    source TEXT NOT NULL,
    message TEXT NOT NULL,
    stack TEXT NOT NULL,
    signature TEXT NOT NULL,
    version TEXT NOT NULL,
    count INTEGER NOT NULL DEFAULT 1,
    created_at TIMESTAMP NOT NULL,
    last_seen TIMESTAMP NOT NULL,
    UNIQUE (node_id, signature)
);

CREATE INDEX crashes_seen ON crashes (node_id, last_seen);

CREATE TABLE update_history (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    object TEXT NOT NULL,
    from_version TEXT NOT NULL DEFAULT '',
    to_version TEXT NOT NULL DEFAULT '',
    actor TEXT NOT NULL DEFAULT '',
    result TEXT NOT NULL,
    error TEXT NOT NULL DEFAULT '',
    job_id TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMP NOT NULL
);

CREATE UNIQUE INDEX update_history_job ON update_history (node_id, job_id, result) WHERE job_id <> '';

CREATE INDEX update_history_time ON update_history (node_id, created_at);

CREATE TABLE firewall_drops (
    id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes (id),
    at DATETIME NOT NULL,
    ip TEXT NOT NULL,
    rule_key TEXT NOT NULL,
    action TEXT NOT NULL,
    protocol TEXT NOT NULL DEFAULT '',
    port INTEGER NOT NULL DEFAULT 0,
    packets INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX firewall_drops_node_at ON firewall_drops (node_id, at);

CREATE INDEX firewall_drops_at ON firewall_drops (at);

CREATE TABLE image_skips (
    node_id TEXT NOT NULL REFERENCES nodes (id),
    runtime TEXT NOT NULL,
    repo TEXT NOT NULL,
    tag TEXT NOT NULL,
    reason TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    PRIMARY KEY (node_id, runtime, repo, tag)
);

CREATE TABLE ssh_known (
    username TEXT NOT NULL,
    ip TEXT NOT NULL,
    first_seen_at DATETIME NOT NULL,
    last_seen_at DATETIME NOT NULL,
    PRIMARY KEY (username, ip)
);

-- +goose Down
PRAGMA user_version = 0;
DROP TABLE ssh_known;
DROP TABLE image_skips;
DROP TABLE firewall_drops;
DROP TABLE update_history;
DROP TABLE crashes;
DROP TABLE guard_findings;
DROP TABLE pg_standbys;
DROP TABLE pg_replicas;
DROP TABLE pg_repl_endpoints;
DROP TABLE terminal_users;
DROP TABLE site_hint_hidden;
DROP TABLE hook_deliveries;
DROP TABLE pg_poolers;
DROP TABLE container_swaps;
DROP TABLE egress_policies;
DROP TABLE egress_rules;
DROP TABLE dns_names;
DROP TABLE egress_stats;
DROP TABLE egress_destinations;
DROP TABLE site_files;
DROP TABLE vuln_responses;
DROP TABLE vuln_ignores;
DROP TABLE vuln_findings;
DROP TABLE vuln_targets;
DROP TABLE trusted_devices;
DROP TABLE firewall_bans;
DROP TABLE firewall_counters;
DROP TABLE alert_reads;
DROP TABLE oauth_grants;
DROP TABLE oauth_clients;
DROP TABLE idempotency_keys;
DROP TABLE mcp_plans;
DROP TABLE agent_join_codes;
DROP TABLE agent_controllers;
DROP TABLE rootless_users;
DROP TABLE pg_pitr;
DROP TABLE library_installs;
DROP TABLE library_apps;
DROP TABLE library_catalogs;
DROP TABLE processes;
DROP TABLE site_tops;
DROP TABLE site_visitors;
DROP TABLE site_stats;
DROP TABLE alert_incidents;
DROP TABLE alert_rules;
DROP TABLE alert_channels;
DROP TABLE metric_points;
DROP TABLE backup_runs;
DROP TABLE backup_repos;
DROP TABLE backup_sets;
DROP TABLE backup_storages;
DROP TABLE pg_dumps;
DROP TABLE pg_secrets;
DROP TABLE pg_instances;
DROP TABLE cron_runs;
DROP TABLE cron_jobs;
DROP TABLE app_releases;
DROP TABLE apps;
DROP TABLE app_keys;
DROP TABLE update_policies;
DROP TABLE image_checks;
DROP TABLE stack_versions;
DROP TABLE stacks;
DROP TABLE container_specs;
DROP TABLE shield_rule_hits;
DROP TABLE shield_stats;
DROP TABLE shield_events;
DROP TABLE firewall_entries;
DROP TABLE firewall_state;
DROP TABLE certificates;
DROP TABLE dns_credentials;
DROP TABLE acme_accounts;
DROP TABLE config_versions;
DROP TABLE sites;
DROP TABLE registries;
DROP TABLE job_logs;
DROP TABLE jobs;
DROP TABLE audit_log;
DROP TABLE known_ips;
DROP TABLE api_tokens;
DROP TABLE sessions;
DROP TABLE webauthn_credentials;
DROP TABLE recovery_codes;
DROP TABLE admin;
DROP TABLE settings;
DROP TABLE nodes;

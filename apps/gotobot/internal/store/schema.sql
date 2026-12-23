CREATE TABLE IF NOT EXISTS tasks (
    id                  TEXT PRIMARY KEY,
    dedupe_key          TEXT NOT NULL UNIQUE,
    request_fingerprint TEXT NOT NULL,
    site                TEXT NOT NULL,
    account             TEXT NOT NULL,
    content_id          TEXT NOT NULL,
    status              TEXT NOT NULL, -- queued | running | partial_uncertain | delivered | failed | cleaned
    record_state        TEXT NOT NULL DEFAULT '', -- precise tasks.Status; scheduling uses status above
    priority            INTEGER NOT NULL DEFAULT 0,
    retry_count         INTEGER NOT NULL DEFAULT 0,
    next_attempt_at     INTEGER NOT NULL DEFAULT 0,
    cleanup_after       INTEGER NOT NULL DEFAULT 0,
    cleanup_attempts    INTEGER NOT NULL DEFAULT 0,
    next_cleanup_at     INTEGER NOT NULL DEFAULT 0,
    payload_json        TEXT NOT NULL,
    last_error          TEXT NOT NULL DEFAULT '',
    queue_state         TEXT NOT NULL DEFAULT 'pending',
    queue_generation    INTEGER NOT NULL DEFAULT 1,
    queue_priority_set  INTEGER NOT NULL DEFAULT 0,
    queue_backend       TEXT NOT NULL DEFAULT '',
    queue_external_id   TEXT NOT NULL DEFAULT '',
    queue_scheduled_at  INTEGER NOT NULL DEFAULT 0,
    queue_lease_until   INTEGER NOT NULL DEFAULT 0,
    queue_enqueued_at   INTEGER NOT NULL DEFAULT 0,
    queue_started_at    INTEGER NOT NULL DEFAULT 0,
    queue_finished_at   INTEGER NOT NULL DEFAULT 0,
    queue_dispatch_attempts INTEGER NOT NULL DEFAULT 0,
    queue_next_dispatch_at INTEGER NOT NULL DEFAULT 0,
    queue_last_error    TEXT NOT NULL DEFAULT '',
    queue_updated_at    INTEGER NOT NULL DEFAULT 0,
    created_at          INTEGER NOT NULL,
    updated_at          INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tasks_created ON tasks(created_at,id);
CREATE INDEX IF NOT EXISTS idx_tasks_sched ON tasks(status, priority DESC, next_attempt_at ASC);

CREATE TABLE IF NOT EXISTS task_deliveries (
    id           TEXT PRIMARY KEY,
    task_id      TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    target_type  TEXT NOT NULL, -- telegram | bilibili | acfun | openlist | qq
    target_key   TEXT NOT NULL,
    account_id   TEXT NOT NULL DEFAULT '',
    required     INTEGER NOT NULL DEFAULT 0,
    route_state  TEXT NOT NULL DEFAULT '',
    attempts     INTEGER NOT NULL DEFAULT 0,
    manual_decision TEXT NOT NULL DEFAULT '',
    remote_paths_json TEXT NOT NULL DEFAULT '',
    openlist_web_url TEXT NOT NULL DEFAULT '',
    openlist_files_json TEXT NOT NULL DEFAULT '',
    archive_notify INTEGER NOT NULL DEFAULT 0 CHECK(archive_notify IN (0,1)),
    archive_notified INTEGER NOT NULL DEFAULT 0 CHECK(archive_notified IN (0,1)),
    ordinal      INTEGER NOT NULL DEFAULT 0,
    status       TEXT NOT NULL, -- pending | running | succeeded | uncertain | failed
    external_id  TEXT NOT NULL DEFAULT '',
    external_url TEXT NOT NULL DEFAULT '',
    remote_state TEXT NOT NULL DEFAULT '',
    reconciled_by TEXT NOT NULL DEFAULT '',
    error_code   TEXT NOT NULL DEFAULT '',
    error_msg    TEXT NOT NULL DEFAULT '',
    receipt_at   INTEGER NOT NULL DEFAULT 0,
    abandoned_at INTEGER NOT NULL DEFAULT 0,
    abandoned_by TEXT NOT NULL DEFAULT '',
    abandon_reason TEXT NOT NULL DEFAULT '',
    updated_at   INTEGER NOT NULL,
    UNIQUE(task_id, target_type, target_key, account_id)
);
CREATE INDEX IF NOT EXISTS idx_deliveries_collection_tasks ON task_deliveries(task_id) WHERE target_type='bilibili' AND status='succeeded';
CREATE INDEX IF NOT EXISTS idx_deliveries_recovery_tasks ON task_deliveries(task_id) WHERE status IN ('running','uncertain');
CREATE INDEX IF NOT EXISTS idx_deliveries_task ON task_deliveries(task_id, status);

CREATE TABLE IF NOT EXISTS task_artifacts (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id        TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    file_path      TEXT NOT NULL,
    file_size      INTEGER NOT NULL DEFAULT 0,
    sha256         TEXT NOT NULL DEFAULT '',
    managed_by_bot INTEGER NOT NULL DEFAULT 1,
    artifact_owner TEXT NOT NULL DEFAULT '',
    artifact_state TEXT NOT NULL DEFAULT '',
    delete_policy TEXT NOT NULL DEFAULT '',
    retain_until INTEGER NOT NULL DEFAULT 0,
    metadata_json TEXT NOT NULL DEFAULT '',
    cleanup_claimed_at INTEGER NOT NULL DEFAULT 0,
    cleaned_at     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_artifacts_path ON task_artifacts(file_path, cleaned_at);

CREATE TABLE IF NOT EXISTS seen_archive (
    source_key  TEXT NOT NULL, -- site:account
    content_id  TEXT NOT NULL,
    is_baseline INTEGER NOT NULL DEFAULT 0,
    seen_at     INTEGER NOT NULL,
    PRIMARY KEY (source_key, content_id)
);

CREATE TABLE IF NOT EXISTS platform_sessions (
    pool_name    TEXT PRIMARY KEY,
    status       TEXT NOT NULL, -- active | paused
    generation   INTEGER NOT NULL DEFAULT 1,
    pause_reason TEXT NOT NULL DEFAULT '',
    paused_at    INTEGER NOT NULL DEFAULT 0,
    resumed_at   INTEGER NOT NULL DEFAULT 0
);

-- Authentication failures are scoped to one immutable login identity.
-- A global risk stop remains on platform_sessions and gates every account.
CREATE TABLE IF NOT EXISTS platform_session_accounts (
    pool_name    TEXT NOT NULL REFERENCES platform_sessions(pool_name) ON DELETE CASCADE,
    account_id   TEXT NOT NULL,
    fingerprint  TEXT NOT NULL,
    status       TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','paused')),
    generation   INTEGER NOT NULL DEFAULT 0 CHECK(generation >= 0),
    pause_reason TEXT NOT NULL DEFAULT '',
    paused_at    INTEGER NOT NULL DEFAULT 0,
    resumed_at   INTEGER NOT NULL DEFAULT 0,
    last_outcome TEXT NOT NULL DEFAULT '',
    last_success_at INTEGER NOT NULL DEFAULT 0,
    last_failure_at INTEGER NOT NULL DEFAULT 0,
    last_used_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (pool_name, account_id)
);

CREATE TABLE IF NOT EXISTS telegram_peers (
    account_id  TEXT NOT NULL,
    peer_kind   TEXT NOT NULL, -- user | chat | channel
    peer_id     INTEGER NOT NULL,
    access_hash INTEGER NOT NULL DEFAULT 0,
    username    TEXT NOT NULL DEFAULT '',
    title       TEXT NOT NULL DEFAULT '',
    updated_at  INTEGER NOT NULL,
    PRIMARY KEY (account_id, peer_kind, peer_id)
);

-- Lossless source records retained for migration, including unknown fields.
CREATE TABLE IF NOT EXISTS legacy_records (
    source_kind TEXT NOT NULL,
    record_key TEXT NOT NULL,
    payload_json TEXT NOT NULL,
    PRIMARY KEY (source_kind, record_key)
);
CREATE TABLE IF NOT EXISTS legacy_sources (
    source_kind TEXT PRIMARY KEY,
    sha256 TEXT NOT NULL,
    record_count INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS legacy_projections (
    source_kind TEXT PRIMARY KEY,
    sha256 TEXT NOT NULL,
    record_count INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS collector_archive (
    archive_key TEXT PRIMARY KEY,
    source_key TEXT NOT NULL,
    content_id TEXT NOT NULL,
    status TEXT NOT NULL,
    task_id TEXT NOT NULL DEFAULT '',
    record_json TEXT NOT NULL,
    UNIQUE(source_key,content_id)
);
CREATE INDEX IF NOT EXISTS idx_collector_archive_source ON collector_archive(source_key,content_id);
CREATE TABLE IF NOT EXISTS collector_replay_cache (
    cache_key TEXT PRIMARY KEY,
    source_key TEXT NOT NULL,
    content_id TEXT NOT NULL,
    record_json TEXT NOT NULL,
    UNIQUE(source_key,content_id)
);
CREATE INDEX IF NOT EXISTS idx_collector_replay_source ON collector_replay_cache(source_key,content_id);
CREATE TABLE IF NOT EXISTS collector_replay_meta (
    cache_key TEXT PRIMARY KEY REFERENCES collector_replay_cache(cache_key) ON DELETE CASCADE,
    published_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_collector_replay_meta_published ON collector_replay_meta(published_at);
CREATE TABLE IF NOT EXISTS collector_replay_runs (
    id TEXT PRIMARY KEY,
    source_key TEXT NOT NULL,
    room_id TEXT NOT NULL,
    target_id TEXT NOT NULL,
    target_json TEXT NOT NULL,
    status TEXT NOT NULL,
    total_seen INTEGER NOT NULL DEFAULT 0,
    completed INTEGER NOT NULL DEFAULT 0,
    last_external_key TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    started_at INTEGER NOT NULL DEFAULT 0,
    completed_at INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT 0,
    queued_revision INTEGER NOT NULL DEFAULT 0,
    UNIQUE(target_id,source_key,room_id)
);
CREATE INDEX IF NOT EXISTS idx_collector_replay_runs_source ON collector_replay_runs(source_key,room_id,status);
CREATE TABLE IF NOT EXISTS collector_replay_messages (
    replay_id TEXT NOT NULL REFERENCES collector_replay_runs(id) ON DELETE CASCADE,
    external_key TEXT NOT NULL,
    status TEXT NOT NULL,
    completed_at INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT 0,
    record_json TEXT NOT NULL,
    PRIMARY KEY(replay_id,external_key)
);
CREATE INDEX IF NOT EXISTS idx_collector_replay_messages_status ON collector_replay_messages(replay_id,status);
CREATE TABLE IF NOT EXISTS collector_state (
    source_key TEXT PRIMARY KEY,
    record_json TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS ops_meta (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS ops_accounts (
    account_id TEXT PRIMARY KEY,
    platform TEXT NOT NULL,
    display_name TEXT NOT NULL,
    purpose TEXT NOT NULL,
    enabled INTEGER NOT NULL CHECK(enabled IN (0,1)),
    status TEXT NOT NULL,
    last_failure TEXT NOT NULL DEFAULT '',
    cooldown_until INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT 0,
    credential_ref TEXT NOT NULL DEFAULT '',
    failure_streak INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_ops_accounts_platform_status ON ops_accounts(platform,status,enabled);
CREATE TABLE IF NOT EXISTS ops_telegram_targets (
    target_id TEXT PRIMARY KEY,
    platform TEXT NOT NULL,
    chat_id INTEGER NOT NULL,
    display_name TEXT NOT NULL,
    enabled INTEGER NOT NULL CHECK(enabled IN (0,1)),
    verification TEXT NOT NULL,
    verified_at INTEGER NOT NULL DEFAULT 0,
    last_failure TEXT NOT NULL DEFAULT '',
    admin_alert INTEGER NOT NULL CHECK(admin_alert IN (0,1)),
    updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS ops_openlist_targets (
    target_id TEXT PRIMARY KEY,
    display_name TEXT NOT NULL,
    base_url TEXT NOT NULL,
    public_base_url TEXT NOT NULL DEFAULT '',
    mount_path TEXT NOT NULL,
    account_id TEXT NOT NULL,
    verify_mode TEXT NOT NULL,
    max_concurrency INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL CHECK(enabled IN (0,1)),
    updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS ops_room_rules (
    room_key TEXT PRIMARY KEY,
    source_platform TEXT NOT NULL,
    person_id TEXT NOT NULL DEFAULT '',
    source_display_name TEXT NOT NULL DEFAULT '',
    telegram_enabled INTEGER NOT NULL CHECK(telegram_enabled IN (0,1)),
    bilibili_enabled INTEGER NOT NULL CHECK(bilibili_enabled IN (0,1)),
    bilibili_account_id TEXT NOT NULL DEFAULT '',
    bilibili_season_id TEXT NOT NULL DEFAULT '',
    bilibili_partition INTEGER NOT NULL DEFAULT 0,
    bilibili_copyright INTEGER NOT NULL DEFAULT 0,
    bilibili_dtime INTEGER NOT NULL DEFAULT 0,
    bilibili_line TEXT NOT NULL DEFAULT '',
    bilibili_submit TEXT NOT NULL DEFAULT '',
    bilibili_dynamic TEXT NOT NULL DEFAULT '',
    bilibili_no_reprint INTEGER NOT NULL DEFAULT 0 CHECK(bilibili_no_reprint IN (0,1)),
    acfun_enabled INTEGER NOT NULL CHECK(acfun_enabled IN (0,1)),
    acfun_account_id TEXT NOT NULL DEFAULT '',
    openlist_enabled INTEGER NOT NULL DEFAULT 0 CHECK(openlist_enabled IN (0,1)),
    openlist_remote_dir TEXT NOT NULL DEFAULT '',
    title_template TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    version INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS ops_room_rule_telegram_targets (
    room_key TEXT NOT NULL REFERENCES ops_room_rules(room_key) ON DELETE CASCADE,
    ordinal INTEGER NOT NULL,
    target_id TEXT NOT NULL,
    PRIMARY KEY(room_key,ordinal)
);
CREATE TABLE IF NOT EXISTS ops_room_rule_openlist_targets (
    room_key TEXT NOT NULL REFERENCES ops_room_rules(room_key) ON DELETE CASCADE,
    ordinal INTEGER NOT NULL,
    target_id TEXT NOT NULL,
    PRIMARY KEY(room_key,ordinal)
);
CREATE TABLE IF NOT EXISTS ops_room_rule_tags (
    room_key TEXT NOT NULL REFERENCES ops_room_rules(room_key) ON DELETE CASCADE,
    ordinal INTEGER NOT NULL,
    tag TEXT NOT NULL,
    PRIMARY KEY(room_key,ordinal)
);
CREATE TABLE IF NOT EXISTS ops_notification_rules (
    rule_id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    enabled INTEGER NOT NULL CHECK(enabled IN (0,1)),
    updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS ops_notification_rule_events (
    rule_id TEXT NOT NULL REFERENCES ops_notification_rules(rule_id) ON DELETE CASCADE,
    ordinal INTEGER NOT NULL,
    event_type TEXT NOT NULL,
    PRIMARY KEY(rule_id,ordinal)
);
CREATE TABLE IF NOT EXISTS ops_notification_rule_targets (
    rule_id TEXT NOT NULL REFERENCES ops_notification_rules(rule_id) ON DELETE CASCADE,
    ordinal INTEGER NOT NULL,
    target_id TEXT NOT NULL,
    PRIMARY KEY(rule_id,ordinal)
);
CREATE TABLE IF NOT EXISTS ops_integrations (
    platform TEXT PRIMARY KEY,
    enabled INTEGER NOT NULL CHECK(enabled IN (0,1)),
    updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS ops_delivery_failures (
    failure_id TEXT PRIMARY KEY,
    room_key TEXT NOT NULL,
    platform TEXT NOT NULL,
    account_id TEXT NOT NULL,
    account_display_name TEXT NOT NULL,
    stage TEXT NOT NULL,
    error_code TEXT NOT NULL,
    notification_status TEXT NOT NULL,
    occurred_at INTEGER NOT NULL DEFAULT 0,
    current INTEGER NOT NULL CHECK(current IN (0,1)),
    resolved_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_ops_failures_room_occurred ON ops_delivery_failures(room_key,occurred_at);
CREATE INDEX IF NOT EXISTS tasks_prune_age ON tasks(coalesce(nullif(updated_at,0),created_at),id) WHERE status IN ('delivered','failed','cleaned');

CREATE TABLE IF NOT EXISTS recording_sessions (
 original_path TEXT NOT NULL DEFAULT '', original_size INTEGER NOT NULL DEFAULT 0, original_sha256 TEXT NOT NULL DEFAULT '',
 delete_after_delivery INTEGER NOT NULL DEFAULT 0 CHECK(delete_after_delivery IN (0,1)),
 site TEXT NOT NULL, account TEXT NOT NULL, content_id TEXT NOT NULL,
 file_path TEXT NOT NULL UNIQUE, file_size INTEGER NOT NULL DEFAULT 0,
 sha256 TEXT NOT NULL DEFAULT '', task_id TEXT NOT NULL DEFAULT '',
 state TEXT NOT NULL CHECK(state IN ('capturing','ready','submitted','interrupted')),
 PRIMARY KEY(site,account,content_id)
);

CREATE INDEX IF NOT EXISTS idx_recording_ready on recording_sessions(site,account,content_id) WHERE state='ready';

CREATE INDEX IF NOT EXISTS idx_recording_capture_owner ON recording_sessions(site,account) WHERE state='capturing';

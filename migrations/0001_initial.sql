-- Initial schema for the local workspace database.
CREATE TABLE client_tokens (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    created_at   DATETIME NOT NULL,
    last_used_at DATETIME,
    revoked_at   DATETIME
);

CREATE TABLE repositories (
    id             TEXT PRIMARY KEY,
    name           TEXT NOT NULL UNIQUE,
    path           TEXT NOT NULL UNIQUE,
    default_branch TEXT NOT NULL DEFAULT '',
    created_at     DATETIME NOT NULL
);

CREATE TABLE tasks (
    id                  TEXT PRIMARY KEY,
    title               TEXT NOT NULL,
    description         TEXT NOT NULL DEFAULT '',
    repository_id       TEXT NOT NULL DEFAULT '',
    repo_path           TEXT NOT NULL DEFAULT '',
    working_dir         TEXT NOT NULL DEFAULT '',
    branch              TEXT NOT NULL DEFAULT '',
    worktree_path       TEXT NOT NULL DEFAULT '',
    provider            TEXT NOT NULL,
    category            TEXT NOT NULL,
    mode                TEXT NOT NULL DEFAULT 'interactive',
    isolation           TEXT NOT NULL DEFAULT 'auto',
    status              TEXT NOT NULL,
    status_reason       TEXT NOT NULL DEFAULT '',
    progress            REAL,
    session_id          TEXT NOT NULL DEFAULT '',
    provider_session_id TEXT NOT NULL DEFAULT '',
    hook_token_hash     TEXT NOT NULL DEFAULT '',
    archived            BOOLEAN NOT NULL DEFAULT 0,
    exit_code           INTEGER,
    created_at          DATETIME NOT NULL,
    updated_at          DATETIME NOT NULL,
    started_at          DATETIME,
    finished_at         DATETIME,
    last_activity_at    DATETIME NOT NULL
);
CREATE INDEX idx_tasks_status ON tasks(status);

CREATE TABLE agent_sessions (
    id                  TEXT PRIMARY KEY,
    task_id             TEXT NOT NULL,
    provider            TEXT NOT NULL,
    tmux_session        TEXT NOT NULL,
    provider_session_id TEXT NOT NULL DEFAULT '',
    working_dir         TEXT NOT NULL DEFAULT '',
    state               TEXT NOT NULL,
    log_path            TEXT NOT NULL DEFAULT '',
    created_at          DATETIME NOT NULL,
    updated_at          DATETIME NOT NULL,
    ended_at            DATETIME
);
CREATE INDEX idx_agent_sessions_task ON agent_sessions(task_id);

CREATE TABLE events (
    seq         INTEGER PRIMARY KEY AUTOINCREMENT,
    id          TEXT NOT NULL UNIQUE,
    type        TEXT NOT NULL,
    source      TEXT NOT NULL,
    severity    TEXT NOT NULL,
    task_id     TEXT NOT NULL DEFAULT '',
    session_id  TEXT NOT NULL DEFAULT '',
    session_seq INTEGER NOT NULL DEFAULT 0,
    message     TEXT NOT NULL DEFAULT '',
    payload     TEXT NOT NULL DEFAULT '{}',
    created_at  DATETIME NOT NULL
);
CREATE INDEX idx_events_task ON events(task_id, seq);
CREATE INDEX idx_events_session ON events(session_id, session_seq);

CREATE TABLE notifications (
    id          TEXT PRIMARY KEY,
    event_seq   INTEGER NOT NULL,
    event_id    TEXT NOT NULL,
    type        TEXT NOT NULL,
    source      TEXT NOT NULL,
    severity    TEXT NOT NULL,
    task_id     TEXT NOT NULL DEFAULT '',
    session_id  TEXT NOT NULL DEFAULT '',
    approval_id TEXT NOT NULL DEFAULT '',
    message     TEXT NOT NULL,
    actions     TEXT NOT NULL DEFAULT '[]',
    read_at     DATETIME,
    created_at  DATETIME NOT NULL
);
CREATE INDEX idx_notifications_seq ON notifications(event_seq);

CREATE TABLE approval_requests (
    id            TEXT PRIMARY KEY,
    task_id       TEXT NOT NULL,
    session_id    TEXT NOT NULL DEFAULT '',
    provider      TEXT NOT NULL,
    action        TEXT NOT NULL,
    target        TEXT NOT NULL DEFAULT '',
    reason        TEXT NOT NULL DEFAULT '',
    risk_level    TEXT NOT NULL,
    tool_input    TEXT NOT NULL DEFAULT '{}',
    status        TEXT NOT NULL,
    decision_note TEXT NOT NULL DEFAULT '',
    decided_at    DATETIME,
    created_at    DATETIME NOT NULL,
    expires_at    DATETIME NOT NULL
);
CREATE INDEX idx_approvals_status ON approval_requests(status);

CREATE TABLE command_history (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    input      TEXT NOT NULL,
    command    TEXT NOT NULL DEFAULT '',
    args       TEXT NOT NULL DEFAULT '{}',
    status     TEXT NOT NULL,
    result     TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL
);

CREATE TABLE host_metrics (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    cpu_percent     REAL NOT NULL,
    mem_percent     REAL NOT NULL,
    disk_percent    REAL NOT NULL,
    load1           REAL NOT NULL,
    active_sessions INTEGER NOT NULL,
    running_tasks   INTEGER NOT NULL,
    created_at      DATETIME NOT NULL
);
CREATE INDEX idx_host_metrics_created ON host_metrics(created_at);

CREATE TABLE agent_usage (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id               TEXT NOT NULL,
    provider              TEXT NOT NULL,
    session_id            TEXT NOT NULL DEFAULT '',
    input_tokens          INTEGER NOT NULL DEFAULT 0,
    output_tokens         INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens     INTEGER NOT NULL DEFAULT 0,
    cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
    cost_usd              REAL,
    source                TEXT NOT NULL,
    created_at            DATETIME NOT NULL,
    updated_at            DATETIME NOT NULL,
    UNIQUE(task_id, session_id)
);

CREATE TABLE application_settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at DATETIME NOT NULL
);

CREATE TABLE audit_logs (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    actor      TEXT NOT NULL,
    action     TEXT NOT NULL,
    target     TEXT NOT NULL DEFAULT '',
    detail     TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL
);
CREATE INDEX idx_audit_created ON audit_logs(created_at);

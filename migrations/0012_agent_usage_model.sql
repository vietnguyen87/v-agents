-- Usage rows are per task session and model: a session that used two models has two rows,
-- and their sum is the session. Rows stored before get no model ('', shown as "unknown").
-- SQLite cannot change a UNIQUE constraint in place, so the table is rebuilt.
CREATE TABLE agent_usage_new (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id               TEXT NOT NULL,
    provider              TEXT NOT NULL,
    session_id            TEXT NOT NULL DEFAULT '',
    model                 TEXT NOT NULL DEFAULT '',
    input_tokens          INTEGER NOT NULL DEFAULT 0,
    output_tokens         INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens     INTEGER NOT NULL DEFAULT 0,
    cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
    cost_usd              REAL,
    source                TEXT NOT NULL,
    created_at            DATETIME NOT NULL,
    updated_at            DATETIME NOT NULL,
    UNIQUE(task_id, session_id, model)
);
INSERT INTO agent_usage_new (id, task_id, provider, session_id, model, input_tokens, output_tokens, cache_read_tokens,
    cache_creation_tokens, cost_usd, source, created_at, updated_at)
SELECT id, task_id, provider, session_id, '', input_tokens, output_tokens, cache_read_tokens,
    cache_creation_tokens, cost_usd, source, created_at, updated_at
FROM agent_usage;
DROP TABLE agent_usage;
ALTER TABLE agent_usage_new RENAME TO agent_usage;

-- Test, build and lint commands an agent ran, as its hooks or transcript reported them.
-- The agent holds the hook token, so these are recorded results, not verified ones.
CREATE TABLE check_runs (
  id TEXT PRIMARY KEY,
  task_id TEXT NOT NULL,
  session_id TEXT NOT NULL DEFAULT '',     -- hostd session the run happened in (Open Terminal)
  provider TEXT NOT NULL,
  ref TEXT NOT NULL,                       -- provider item id, for de-duplication
  kind TEXT NOT NULL,                      -- test | build | lint
  check_text TEXT NOT NULL,                -- normalized check, no env assignments, redacted, <= 200 chars
  result TEXT NOT NULL,                    -- pass | fail | unknown | interrupted
  exit_code INTEGER,                       -- NULL unless the exit code belongs to the check
  output_tail TEXT NOT NULL DEFAULT '',    -- redacted last 2000 chars, fail/interrupted only
  duration_ms INTEGER NOT NULL DEFAULT 0,
  recorded_head TEXT NOT NULL DEFAULT '',  -- HEAD (or the empty tree) when fingerprinted
  fingerprint TEXT NOT NULL DEFAULT '',    -- '' = work tree state at check time unknown
  observed_at DATETIME NOT NULL,           -- reported finish time, clamped to [task created, now]
  created_at DATETIME NOT NULL             -- hostd time; ranking uses this
);
CREATE UNIQUE INDEX idx_check_runs_task_ref ON check_runs(task_id, ref);
CREATE INDEX idx_check_runs_task_created ON check_runs(task_id, created_at);

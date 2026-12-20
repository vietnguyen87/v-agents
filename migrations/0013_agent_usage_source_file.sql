-- A transcript (Claude) or rollout (Codex) holds counts cumulative for its file, and a resumed
-- session reads the same file again, so a task keeps one usage per file: rows now name their
-- file. Claude transcript rows stored before are named from their session's provider session
-- id (Claude names the file <session id>.jsonl). Among a task's sessions that read the same
-- file only the newest session's rows stay: its numbers already include the earlier ones.
-- Headless rows (counts of one run) keep no file.
ALTER TABLE agent_usage ADD COLUMN source_file TEXT NOT NULL DEFAULT '';
UPDATE agent_usage
SET source_file = (SELECT s.provider_session_id || '.jsonl' FROM agent_sessions s WHERE s.id = agent_usage.session_id)
WHERE source = 'claude transcript'
  AND EXISTS (SELECT 1 FROM agent_sessions s WHERE s.id = agent_usage.session_id AND s.provider_session_id <> '');
DELETE FROM agent_usage
WHERE source_file <> ''
  AND EXISTS (SELECT 1 FROM agent_usage n
              WHERE n.task_id = agent_usage.task_id AND n.source_file = agent_usage.source_file
                AND n.session_id <> agent_usage.session_id
                AND (n.updated_at > agent_usage.updated_at OR (n.updated_at = agent_usage.updated_at AND n.id > agent_usage.id)));

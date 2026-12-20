-- Who produced a check run: 'agent' (its hooks or transcript reported it; recorded, not
-- verified) or 'hostd' (hostd ran the repository's verify command itself in the task's work tree).
ALTER TABLE check_runs ADD COLUMN source TEXT NOT NULL DEFAULT 'agent';

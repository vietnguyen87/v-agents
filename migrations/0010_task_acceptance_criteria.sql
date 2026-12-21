-- What "done" means for the task: a JSON array of one-line strings, fixed when the task
-- is created and sent in the prompt of every new session. Empty means none.
ALTER TABLE tasks ADD COLUMN acceptance_criteria TEXT NOT NULL DEFAULT '';

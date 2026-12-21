-- The model and reasoning effort the task asked for, passed to the agent CLI at every
-- launch and resume. Empty means the agent's own default.
ALTER TABLE tasks ADD COLUMN model TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN effort TEXT NOT NULL DEFAULT '';

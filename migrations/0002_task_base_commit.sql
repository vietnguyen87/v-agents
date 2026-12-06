-- The commit a task's working tree was at when the task first started; the base of its diff.
ALTER TABLE tasks ADD COLUMN base_commit TEXT NOT NULL DEFAULT '';

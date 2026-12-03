-- When hostd removed the task's worktree (archive or explicit removal); NULL while it exists.
-- Resume recreates the worktree and clears it.
ALTER TABLE tasks ADD COLUMN worktree_removed_at DATETIME NULL;

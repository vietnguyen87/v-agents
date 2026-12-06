-- The start point the user asked for ("Branch from"): a branch, remote-tracking ref or
-- commit. Empty means workspace.default_base_ref at launch. Only used for a new worktree.
ALTER TABLE tasks ADD COLUMN base_ref TEXT NOT NULL DEFAULT '';

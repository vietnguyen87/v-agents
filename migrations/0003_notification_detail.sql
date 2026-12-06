-- The agent's last reply (redacted, capped) shown with a waiting-for-input notification.
ALTER TABLE notifications ADD COLUMN detail TEXT NOT NULL DEFAULT '';

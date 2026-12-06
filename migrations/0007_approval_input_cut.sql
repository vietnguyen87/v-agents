-- Set when the approval's target (command, path or URL) was too long to store whole (over
-- 8000 bytes): the phone then cannot show all of it, so it can only be rejected there.
ALTER TABLE approval_requests ADD COLUMN input_cut BOOLEAN NOT NULL DEFAULT 0;

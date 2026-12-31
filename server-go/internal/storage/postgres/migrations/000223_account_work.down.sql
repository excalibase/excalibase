DROP TRIGGER IF EXISTS app_forget_stopper ON apps;
DROP FUNCTION IF EXISTS app_forget_stopper();
UPDATE apps SET doc = doc - 'stoppedBy' WHERE doc ? 'stoppedBy';
ALTER TABLE abuse_suspension_apps DROP COLUMN IF EXISTS failed_starts, DROP COLUMN IF EXISTS refused_starts, DROP COLUMN IF EXISTS start_after;
DELETE FROM due_work WHERE kind IN ('account_close', 'account_open');
ALTER TABLE due_work DROP COLUMN IF EXISTS keep_until;

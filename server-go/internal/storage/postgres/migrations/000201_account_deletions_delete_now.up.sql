-- EXC-1111c: an account can be deleted now, at the request or during its 7 days. delete_now marks a deletion with
-- no grace period (due at once, no cancel link, its projects deleted now instead of scheduled). A confirming row
-- carries the choice to the request its mailed link ends in. now_confirm_by is the expiry of the second mailed
-- link an account with no password uses to delete now during its grace (its digest is confirm_hash, which a
-- pending row never used).
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on this table
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a column with a constant default; the previous binary neither reads nor writes it (a row it leaves at false is a plain 7-day deletion)
ALTER TABLE account_deletions ADD COLUMN IF NOT EXISTS delete_now BOOLEAN NOT NULL DEFAULT false;
-- old-binary-safe: a nullable column with no default; the previous binary neither reads nor writes it
ALTER TABLE account_deletions ADD COLUMN IF NOT EXISTS now_confirm_by TIMESTAMPTZ;

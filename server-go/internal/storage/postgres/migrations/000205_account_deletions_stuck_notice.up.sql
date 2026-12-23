-- EXC-1127: the one mail to the holder of a delete-now that could not finish within a day. stuck_notified_at is
-- the claim taken before the mail is sent, so two replicas send one, and given back when the send fails.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on this table
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a nullable column with no default; the previous binary neither reads nor writes it
ALTER TABLE account_deletions ADD COLUMN IF NOT EXISTS stuck_notified_at TIMESTAMPTZ;

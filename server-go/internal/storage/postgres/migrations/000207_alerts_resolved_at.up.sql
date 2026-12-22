-- EXC-1146: when an alert closed, so the Alerts page can show a resolved alert with its fired and resolved times.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on this table
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a nullable column with no default; the previous binary neither reads nor writes it
ALTER TABLE alerts ADD COLUMN IF NOT EXISTS resolved_at TIMESTAMPTZ;

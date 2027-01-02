-- EXC-1563: the organisations staff ordered deleted with this suspension; a server that goes on with them reads it here.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a long write
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: an older server never names it, and its release removes the row and so the order.
ALTER TABLE abuse_suspensions ADD COLUMN IF NOT EXISTS delete_orgs TEXT[] NOT NULL DEFAULT '{}';

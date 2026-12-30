-- EXC-1382: an organization at zero credit that never had a database may make the one Free database.
-- Nothing recorded that one was had once it was deleted, so the organization now remembers its first.
-- Three files, each locking one table: orgs is read by every request and must not be held while a migration waits
-- for database_instances. The marks come last, so a database that runs in between is not missed.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a create
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a new nullable column; the old release neither reads nor writes it
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS first_database_at TIMESTAMPTZ;

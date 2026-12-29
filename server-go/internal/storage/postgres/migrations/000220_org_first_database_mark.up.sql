-- EXC-1382: every organization that exists now counts as having had a database, since a deleted one left no trace.
-- After the trigger of 000219, so a first database that ran since 000218 counts too.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a create
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: fills only the new column, once
UPDATE orgs SET first_database_at = now() WHERE first_database_at IS NULL;

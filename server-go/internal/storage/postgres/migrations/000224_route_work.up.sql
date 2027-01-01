-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a long write
SET LOCAL lock_timeout = '10s';

-- A route of named steps for one project (delete, pause, resume, create, restore) is one row of kind 'project', so a
-- project has at most one open route.
-- old-binary-safe: an older server claims only the kinds it knows and never names these columns.
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS route TEXT NOT NULL DEFAULT '';
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT '';
-- every step planned when the route began: a server that does not know them all leaves the row alone
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS steps TEXT[] NOT NULL DEFAULT '{}';
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS done TEXT[] NOT NULL DEFAULT '{}';
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS undoing BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS failures INTEGER NOT NULL DEFAULT 0;
-- how often the step found what it waits for not ready
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS looks INTEGER NOT NULL DEFAULT 0;
-- its last step hung, or failed while a service of ours was silent
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS hung BOOLEAN NOT NULL DEFAULT FALSE;
-- the last finished step, or the end of a wait on purpose: what is older than an hour raises the alarm
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS moved_at TIMESTAMPTZ;
-- names only, never a password or a key
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS data JSONB NOT NULL DEFAULT '{}';
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS begun_at TIMESTAMPTZ;
-- grows with every click and every claim, over all projects; shown where a dangerous step takes effect
CREATE SEQUENCE IF NOT EXISTS route_number;
-- the highest number also noted outside this database. An ordinary row: Postgres saves a sequence 32 numbers ahead, so
-- after a restore the sequence looks newer than the database is
CREATE TABLE IF NOT EXISTS route_noted (one BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (one), number BIGINT NOT NULL, stopped_at TIMESTAMPTZ);
-- old-binary-safe: a table of its own, an older server never reads it
INSERT INTO route_noted (number) VALUES (0) ON CONFLICT DO NOTHING;
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS number BIGINT NOT NULL DEFAULT 0;
-- staff hold this job: no server takes it until they let it go, whatever the customer clicks
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS on_hold BOOLEAN NOT NULL DEFAULT FALSE;

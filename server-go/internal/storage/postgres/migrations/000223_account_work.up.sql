-- EXC-1441: a suspension and a release are finished from due_work: the row is written with the change itself.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a long write
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: an older server never names it. The row may not be removed before this: a stop begun earlier can still land.
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS keep_until TIMESTAMPTZ;

-- starts of a release that came to nothing, those refused for the plan or the disk, and when the next may be; infinity:
-- given up until staff clicks release again. An older server names none of them and starts such an app at its click.
ALTER TABLE abuse_suspension_apps ADD COLUMN IF NOT EXISTS failed_starts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE abuse_suspension_apps ADD COLUMN IF NOT EXISTS refused_starts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE abuse_suspension_apps ADD COLUMN IF NOT EXISTS start_after TIMESTAMPTZ;

-- An app that runs was stopped by nobody. Here and not in the code, so that it also holds for a start by a server that
-- does not know the name: beside a newer one, or after going back.
-- old-binary-safe: a new function, used only by the trigger below
CREATE OR REPLACE FUNCTION app_forget_stopper() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.doc := NEW.doc - 'stoppedBy';
    RETURN NEW;
END
$$;
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS app_forget_stopper ON apps;
-- old-binary-safe: it removes only a field the older release does not know
CREATE TRIGGER app_forget_stopper BEFORE UPDATE OF status ON apps
    FOR EACH ROW WHEN (NEW.status NOT IN ('PAUSING', 'PAUSED') AND NEW.doc ? 'stoppedBy')
    EXECUTE FUNCTION app_forget_stopper();

-- contract-step: floor 1 leaves the floor as it is; no release is shut out by this file
INSERT INTO schema_compat (min_binary_migration) VALUES (1)
  ON CONFLICT (id) DO UPDATE SET min_binary_migration =
  GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration);

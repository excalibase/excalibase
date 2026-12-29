-- EXC-1382: the organization remembers the first database that runs.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a create
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a new function, used only by the trigger below
CREATE OR REPLACE FUNCTION org_remember_first_database() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE orgs SET first_database_at = now() WHERE id = NEW.org_id AND first_database_at IS NULL;
    RETURN NULL;
END
$$;

-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS org_first_database ON database_instances;
-- no_database is watched too: adding a database to an empty project turns ACTIVE first and clears it second.
-- old-binary-safe: an AFTER trigger that writes only the new column, so the old release's writes are unchanged
CREATE TRIGGER org_first_database AFTER INSERT OR UPDATE OF status, no_database ON database_instances
    FOR EACH ROW WHEN (NEW.status = 'ACTIVE' AND NOT NEW.no_database)
    EXECUTE FUNCTION org_remember_first_database();

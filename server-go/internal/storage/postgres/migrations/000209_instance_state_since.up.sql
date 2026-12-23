-- When each database entered the state it is in (EXC-1177). updated_at moves with every build stage and
-- deletion retry, and created_at predates a retry or an in-place restore, so neither gives an age.
-- Rows already there count from this migration: never older than the truth.
-- old-binary-safe: a column the previous release neither reads nor writes; its inserts take the default
ALTER TABLE database_instances ADD COLUMN IF NOT EXISTS state_since TIMESTAMPTZ NOT NULL DEFAULT now();

-- The states a database can be stuck in, under the names the metric uses; any other status is itself.
-- old-binary-safe: a new function only this column's trigger and its reader call
CREATE OR REPLACE FUNCTION database_instance_state(status TEXT, current_step TEXT, kind TEXT) RETURNS TEXT AS $$
    SELECT CASE
        WHEN status = 'PROVISIONING' AND kind = 'READ_REPLICA' THEN 'creating_replica'
        WHEN status = 'PROVISIONING' THEN 'creating'
        WHEN status = 'RESTORING' AND current_step = 'RESTORE_INTERRUPTED' THEN 'restore_interrupted'
        WHEN status = 'RESTORING' THEN 'restoring'
        WHEN status IN ('DELETING', 'BACKUPS_PENDING_DELETE') THEN 'deleting'
        ELSE status
    END
$$ LANGUAGE sql IMMUTABLE;

-- old-binary-safe: a new function only this column's trigger calls
CREATE OR REPLACE FUNCTION database_instances_state_since() RETURNS TRIGGER AS $$
BEGIN
    NEW.state_since := now();
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: replaced below by the same trigger under the same name
DROP TRIGGER IF EXISTS dbi_state_since ON database_instances;
-- old-binary-safe: stamps the new column only, so the previous release's writes are unchanged
CREATE TRIGGER dbi_state_since
    BEFORE UPDATE OF status, current_step, kind ON database_instances
    FOR EACH ROW
    WHEN (database_instance_state(OLD.status, OLD.current_step, OLD.kind)
          IS DISTINCT FROM database_instance_state(NEW.status, NEW.current_step, NEW.kind))
    EXECUTE FUNCTION database_instances_state_since();

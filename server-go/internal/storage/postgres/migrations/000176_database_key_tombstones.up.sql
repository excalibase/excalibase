-- EXC-975 (EXC-444 phase 3): an access policy names a database by its internal key, so a key must never
-- be issued twice. This table keeps every key ever inserted into database_instances: the key and when,
-- nothing else. It has no foreign key and no project_id column, so deleting a database, project or
-- organisation never touches it. Triggers fill and check it, so an older binary stays correct too.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a long write
SET LOCAL lock_timeout = '10s';

-- IF NOT EXISTS: the down file keeps this table, so a down then up must keep every key already recorded.
CREATE TABLE IF NOT EXISTS database_key_tombstones (
    database_key TEXT PRIMARY KEY,
    issued_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- old-binary-safe: a function only the new triggers call; it writes only the new table
CREATE OR REPLACE FUNCTION dbi_remember_key() RETURNS TRIGGER AS $$
BEGIN
    INSERT INTO database_key_tombstones (database_key) VALUES (NEW.project_id) ON CONFLICT (database_key) DO NOTHING;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: a function only the new triggers call; it refuses a key that was issued and has no live row
CREATE OR REPLACE FUNCTION dbi_refuse_issued_key() RETURNS TRIGGER AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM database_key_tombstones WHERE database_key = NEW.project_id) THEN
        -- FOR KEY SHARE waits for an uncommitted delete of the key, then sees the row gone; a rollback leaves it, so the primary key refuses.
        PERFORM 1 FROM database_instances WHERE project_id = NEW.project_id FOR KEY SHARE;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'database key % was issued before', NEW.project_id
                USING ERRCODE = 'unique_violation', CONSTRAINT = 'database_key_tombstones_pkey';
        END IF;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: a BEFORE INSERT trigger that refuses only a key issued before; the old release draws random 10-character keys
CREATE TRIGGER dbi_refuse_issued_key BEFORE INSERT ON database_instances
    FOR EACH ROW EXECUTE FUNCTION dbi_refuse_issued_key();

-- old-binary-safe: refuses a rename onto a key issued before; the old release never renames a key
CREATE TRIGGER dbi_refuse_issued_key_rename BEFORE UPDATE OF project_id ON database_instances
    FOR EACH ROW WHEN (OLD.project_id IS DISTINCT FROM NEW.project_id) EXECUTE FUNCTION dbi_refuse_issued_key();

-- old-binary-safe: an AFTER INSERT trigger that only adds a row to the new table, in the transaction of the insert
CREATE TRIGGER dbi_remember_key AFTER INSERT ON database_instances
    FOR EACH ROW EXECUTE FUNCTION dbi_remember_key();

-- old-binary-safe: an AFTER UPDATE trigger that only adds a row to the new table
CREATE TRIGGER dbi_remember_key_rename AFTER UPDATE OF project_id ON database_instances
    FOR EACH ROW WHEN (OLD.project_id IS DISTINCT FROM NEW.project_id) EXECUTE FUNCTION dbi_remember_key();

-- CREATE TRIGGER above holds a lock that keeps inserts out until this file commits, so no row slips between backfill and trigger.
-- old-binary-safe: backfill of the new table only, in the same transaction as the triggers
INSERT INTO database_key_tombstones (database_key) SELECT project_id FROM database_instances ON CONFLICT (database_key) DO NOTHING;

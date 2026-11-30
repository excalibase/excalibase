-- EXC-940 (EXC-764, R1 expand, P1a): a project becomes a container above its
-- databases. Today's database_instances row stays the database; a new projects
-- table holds the container, and database_instances.container_id points at it.
--
-- The previous binary knows none of this, so mirror triggers keep one
-- container per database row it writes. They never fail its write: an error
-- is recorded in container_sync_errors and the scheduled parity check alerts.
-- One transaction, in this order: refuse, tables, column, functions, each
-- trigger, then the backfill (a trigger is created before its backfill, so a
-- row committed in between is not lost). Safe to run again.

-- old-binary-safe: refuses to run and changes nothing when a database id would collide with the container prefix
DO $$
DECLARE
    clashing TEXT;
BEGIN
    SELECT string_agg(project_id, ', ' ORDER BY project_id) INTO clashing
    FROM database_instances WHERE left(project_id, 4) = 'prj-';
    IF clashing IS NOT NULL THEN
        RAISE EXCEPTION 'R1 refused: database ids start with the container prefix, change these ids first: %', clashing
            USING ERRCODE = '23505';
    END IF;
END $$;

-- The container. Ids are prj- plus 12 lowercase base32 characters, so a
-- namespace name can contain one. Never reused, never changed.
CREATE TABLE IF NOT EXISTS projects (
    id TEXT PRIMARY KEY CHECK (id ~ '^prj-[a-z2-7]{12}$'),
    org_id TEXT NOT NULL,
    owner_id TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL DEFAULT '',
    namespace TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'ACTIVE'
        CHECK (status IN ('ACTIVE', 'PENDING_DELETION', 'DELETING', 'BACKUPS_PENDING_DELETE', 'DELETED')),
    deletion_scheduled_at TIMESTAMPTZ,
    deletion_due_at TIMESTAMPTZ,
    -- The id the project had as a database, so a re-insert of it and the id of a deleted stub resolve.
    legacy_id TEXT UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at TIMESTAMPTZ
);

-- What a trigger could not do, and what it did that a person must look at.
-- Nothing deletes a row; resolved_at is set once someone has dealt with it.
CREATE TABLE IF NOT EXISTS container_sync_errors (
    id BIGSERIAL PRIMARY KEY,
    at TIMESTAMPTZ NOT NULL DEFAULT now(),
    trigger_name TEXT NOT NULL,
    table_name TEXT NOT NULL,
    key TEXT NOT NULL DEFAULT '',
    sqlstate TEXT NOT NULL DEFAULT '',
    message TEXT NOT NULL DEFAULT '',
    level TEXT NOT NULL DEFAULT 'error' CHECK (level IN ('error', 'info')),
    resolved_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_container_sync_errors_open ON container_sync_errors (at) WHERE resolved_at IS NULL;

ALTER TABLE database_instances ADD COLUMN IF NOT EXISTS container_id TEXT;

CREATE INDEX IF NOT EXISTS idx_database_instances_container_id ON database_instances (container_id);

-- old-binary-safe: a pure function that only maps a database status to a container status
CREATE OR REPLACE FUNCTION container_status_of(db_status TEXT) RETURNS TEXT AS $$
    SELECT CASE WHEN db_status IN ('PENDING_DELETION', 'DELETING', 'BACKUPS_PENDING_DELETE') THEN db_status ELSE 'ACTIVE' END
$$ LANGUAGE sql IMMUTABLE;

-- old-binary-safe: writes only container_sync_errors, and never raises
CREATE OR REPLACE FUNCTION container_sync_record(p_trigger TEXT, p_table TEXT, p_key TEXT, p_sqlstate TEXT, p_message TEXT, p_level TEXT DEFAULT 'error')
RETURNS void AS $$
BEGIN
    INSERT INTO container_sync_errors (trigger_name, table_name, key, sqlstate, message, level)
    VALUES (p_trigger, p_table, p_key, p_sqlstate, p_message, p_level);
EXCEPTION WHEN OTHERS THEN
    -- Last resort: the table that records failures failed too. The write goes on.
    RAISE WARNING 'container sync: could not record % for %: % (%)', p_trigger, p_key, p_message, SQLERRM;
END;
$$ LANGUAGE plpgsql;

-- The only function that mints a container id. Returns the container for a
-- database row: the one a retry of the same id left behind (same org, no live
-- database holding it), else a new one that carries the row's id as legacy_id.
-- old-binary-safe: writes only the new projects table
CREATE OR REPLACE FUNCTION dbi_ensure_container(r database_instances) RETURNS TEXT AS $$
DECLARE
    existing projects%ROWTYPE;
    alphabet CONSTANT TEXT := 'abcdefghijklmnopqrstuvwxyz234567';
    random_bytes BYTEA;
    suffix TEXT;
    minted TEXT;
    attempts INT := 0;
    legacy_taken BOOLEAN := FALSE;
BEGIN
    SELECT * INTO existing FROM projects WHERE legacy_id = r.project_id FOR UPDATE;
    IF FOUND THEN
        IF existing.org_id = r.org_id AND NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.container_id = existing.id) THEN
            UPDATE projects SET status = 'ACTIVE', deleted_at = NULL, updated_at = now() WHERE id = existing.id;
            RETURN existing.id;
        END IF;
        legacy_taken := TRUE;
        PERFORM container_sync_record('T1', 'database_instances', r.project_id, '',
            'legacy_id is held by container ' || existing.id || ' of another org or with a live database: new container has no legacy_id');
    END IF;
    LOOP
        random_bytes := decode(replace(gen_random_uuid()::text, '-', ''), 'hex');
        suffix := '';
        -- Bytes 6 and 8 of a v4 uuid are partly fixed; the other 14 are random.
        FOR i IN 0..15 LOOP
            CONTINUE WHEN i IN (6, 8);
            EXIT WHEN length(suffix) = 12;
            suffix := suffix || substr(alphabet, (get_byte(random_bytes, i) % 32) + 1, 1);
        END LOOP;
        minted := 'prj-' || suffix;
        BEGIN
            INSERT INTO projects (id, org_id, owner_id, name, namespace, status, deletion_scheduled_at, deletion_due_at, legacy_id, created_at)
            VALUES (minted, r.org_id, r.owner_id, coalesce(r.project_name, ''), r.namespace, container_status_of(r.status),
                    r.deletion_scheduled_at, r.deletion_due_at,
                    CASE WHEN legacy_taken THEN NULL ELSE r.project_id END, coalesce(r.created_at, now()));
            RETURN minted;
        EXCEPTION WHEN unique_violation THEN
            attempts := attempts + 1;
            IF attempts >= 5 THEN
                RAISE;
            END IF;
        END;
    END LOOP;
END;
$$ LANGUAGE plpgsql;

-- T1: a database row the previous binary inserts gets its container.
-- old-binary-safe: runs in the old binary's insert, never raises, records what fails
CREATE OR REPLACE FUNCTION dbi_t1_container_insert() RETURNS trigger AS $$
BEGIN
    IF current_setting('excalibase.writer', true) = 'v2' OR NEW.container_id IS NOT NULL THEN
        RETURN NEW;
    END IF;
    BEGIN
        NEW.container_id := dbi_ensure_container(NEW);
    EXCEPTION WHEN OTHERS THEN
        PERFORM container_sync_record('T1', 'database_instances', NEW.project_id, SQLSTATE, SQLERRM);
    END;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- T2: an update that changes what the container copies. Repairs a missing
-- container, then copies the changed columns while the container holds this
-- one database. Never touches a container whose status is DELETED.
-- old-binary-safe: runs in the old binary's update, never raises, records what fails
CREATE OR REPLACE FUNCTION dbi_t2_container_update() RETURNS trigger AS $$
BEGIN
    IF current_setting('excalibase.writer', true) = 'v2' THEN
        RETURN NEW;
    END IF;
    BEGIN
        IF NEW.container_id IS NULL OR NOT EXISTS (SELECT 1 FROM projects WHERE id = NEW.container_id) THEN
            NEW.container_id := dbi_ensure_container(NEW);
        END IF;
        IF NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.container_id = NEW.container_id AND d.project_id <> OLD.project_id) THEN
            UPDATE projects SET
                org_id = CASE WHEN OLD.org_id IS DISTINCT FROM NEW.org_id THEN NEW.org_id ELSE org_id END,
                owner_id = CASE WHEN OLD.owner_id IS DISTINCT FROM NEW.owner_id THEN NEW.owner_id ELSE owner_id END,
                name = CASE WHEN OLD.project_name IS DISTINCT FROM NEW.project_name THEN coalesce(NEW.project_name, '') ELSE name END,
                namespace = CASE WHEN OLD.namespace IS DISTINCT FROM NEW.namespace THEN NEW.namespace ELSE namespace END,
                status = CASE WHEN container_status_of(OLD.status) IS DISTINCT FROM container_status_of(NEW.status)
                              THEN container_status_of(NEW.status) ELSE status END,
                deletion_scheduled_at = CASE WHEN OLD.deletion_scheduled_at IS DISTINCT FROM NEW.deletion_scheduled_at
                                             THEN NEW.deletion_scheduled_at ELSE deletion_scheduled_at END,
                deletion_due_at = CASE WHEN OLD.deletion_due_at IS DISTINCT FROM NEW.deletion_due_at
                                       THEN NEW.deletion_due_at ELSE deletion_due_at END,
                updated_at = now()
            WHERE id = NEW.container_id AND status <> 'DELETED';
        END IF;
    EXCEPTION WHEN OTHERS THEN
        PERFORM container_sync_record('T2', 'database_instances', NEW.project_id, SQLSTATE, SQLERRM);
    END;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- T3: the old binary deletes a whole project, after teardown. The container
-- goes with its last database unless apps or sites still hang on it; then it
-- is marked DELETED and left for the sweep and the runbook. Apps and sites
-- are found by project_id here: they gain container_id in the next migration.
-- old-binary-safe: runs in the old binary's delete, never raises, records what fails
CREATE OR REPLACE FUNCTION dbi_t3_container_delete() RETURNS trigger AS $$
BEGIN
    IF current_setting('excalibase.writer', true) = 'v2' OR OLD.container_id IS NULL THEN
        RETURN OLD;
    END IF;
    BEGIN
        IF EXISTS (SELECT 1 FROM database_instances d WHERE d.container_id = OLD.container_id) THEN
            RETURN OLD;
        END IF;
        IF EXISTS (SELECT 1 FROM apps WHERE project_id = OLD.project_id)
           OR EXISTS (SELECT 1 FROM sites WHERE project_id = OLD.project_id) THEN
            UPDATE projects SET status = 'DELETED', deleted_at = now(), updated_at = now() WHERE id = OLD.container_id;
            PERFORM container_sync_record('T3', 'database_instances', OLD.project_id, '',
                'container ' || OLD.container_id || ' kept and marked DELETED: apps or sites remain', 'info');
        ELSE
            DELETE FROM projects WHERE id = OLD.container_id;
        END IF;
    EXCEPTION WHEN OTHERS THEN
        PERFORM container_sync_record('T3', 'database_instances', OLD.project_id, SQLSTATE, SQLERRM);
    END;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: replaced below by the same trigger under the same name
DROP TRIGGER IF EXISTS dbi_t1_container_insert ON database_instances;
-- old-binary-safe: the previous binary's inserts get a container, and its write never fails
CREATE TRIGGER dbi_t1_container_insert
    BEFORE INSERT ON database_instances
    FOR EACH ROW EXECUTE FUNCTION dbi_t1_container_insert();

-- old-binary-safe: replaced below by the same trigger under the same name
DROP TRIGGER IF EXISTS dbi_t2_container_update ON database_instances;
-- old-binary-safe: the previous binary's scope-changing updates reach the container, and its write never fails
CREATE TRIGGER dbi_t2_container_update
    BEFORE UPDATE OF org_id, owner_id, project_name, namespace, status, deletion_scheduled_at, deletion_due_at, no_database
    ON database_instances
    FOR EACH ROW
    WHEN (OLD.org_id IS DISTINCT FROM NEW.org_id
          OR OLD.owner_id IS DISTINCT FROM NEW.owner_id
          OR OLD.project_name IS DISTINCT FROM NEW.project_name
          OR OLD.namespace IS DISTINCT FROM NEW.namespace
          OR OLD.status IS DISTINCT FROM NEW.status
          OR OLD.deletion_scheduled_at IS DISTINCT FROM NEW.deletion_scheduled_at
          OR OLD.deletion_due_at IS DISTINCT FROM NEW.deletion_due_at
          OR OLD.no_database IS DISTINCT FROM NEW.no_database)
    EXECUTE FUNCTION dbi_t2_container_update();

-- old-binary-safe: replaced below by the same trigger under the same name
DROP TRIGGER IF EXISTS dbi_t3_container_delete ON database_instances;
-- old-binary-safe: the previous binary's whole-project delete reaches the container, and its write never fails
CREATE TRIGGER dbi_t3_container_delete
    AFTER DELETE ON database_instances
    FOR EACH ROW EXECUTE FUNCTION dbi_t3_container_delete();

-- Backfill, after the triggers: one container per existing row, stubs
-- included. A row that already has one is skipped, so a second run changes
-- nothing; the id of a container is found again through legacy_id.
-- old-binary-safe: fills the new column and the new table only
UPDATE database_instances d SET container_id = dbi_ensure_container(d) WHERE d.container_id IS NULL;

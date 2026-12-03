-- EXC-943 (EXC-764 P4b, R3): a container the API made empty is native. Its database never drives its
-- status, name or namespace (T2) and never deletes it (T3); a container a trigger made, legacy or not, keeps
-- mirroring. The add-failure columns keep why an add failed after the failed row is removed.

-- old-binary-safe: new columns with defaults; the previous binary never reads them
ALTER TABLE projects ADD COLUMN IF NOT EXISTS native BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE projects ADD COLUMN IF NOT EXISTS add_failure_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN IF NOT EXISTS add_failure_at TIMESTAMPTZ;

-- Containers a trigger made are not native: they carry a legacy id or still hold a database. Every other
-- container is classed native: the empty ones the API made, and, harmlessly, a trigger-made one with no legacy id
-- whose databases are all gone (it is DELETED, and nothing looks it up again). A container made by v2 CreateProject gets the default, TRUE, and the
-- triggers insert native = FALSE explicitly.
-- old-binary-safe: a backfill of the new column only
UPDATE projects SET native = FALSE
WHERE legacy_id IS NOT NULL OR id IN (SELECT container_id FROM database_instances WHERE container_id IS NOT NULL);

-- old-binary-safe: mints a container for the previous binary's insert, as before, marked not native
CREATE OR REPLACE FUNCTION dbi_ensure_container(r database_instances) RETURNS TEXT AS $$
DECLARE
    existing projects%ROWTYPE;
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
        minted := container_mint_id();
        BEGIN
            INSERT INTO projects (id, org_id, owner_id, name, namespace, status, deletion_scheduled_at, deletion_due_at, legacy_id, created_at, native)
            VALUES (minted, r.org_id, r.owner_id, coalesce(r.project_name, ''), r.namespace, container_status_of(r.status),
                    r.deletion_scheduled_at, r.deletion_due_at,
                    CASE WHEN legacy_taken THEN NULL ELSE r.project_id END, coalesce(r.created_at, now()), FALSE);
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

-- old-binary-safe: runs in the previous binary's update, never raises, records what fails
CREATE OR REPLACE FUNCTION dbi_t2_container_update() RETURNS trigger AS $$
BEGIN
    IF current_setting('excalibase.writer', true) = 'v2' THEN
        RETURN NEW;
    END IF;
    BEGIN
        -- A container the API made empty is native: its database never drives its status, name or namespace.
        IF EXISTS (SELECT 1 FROM projects WHERE id = NEW.container_id AND native) THEN
            RETURN NEW;
        END IF;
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

-- old-binary-safe: runs in the previous binary's delete, never raises, records what fails
CREATE OR REPLACE FUNCTION dbi_t3_container_delete() RETURNS trigger AS $$
BEGIN
    IF current_setting('excalibase.writer', true) = 'v2' OR OLD.container_id IS NULL THEN
        RETURN OLD;
    END IF;
    -- A native container outlives its databases: only its own delete removes it.
    IF EXISTS (SELECT 1 FROM projects WHERE id = OLD.container_id AND native) THEN
        RETURN OLD;
    END IF;
    BEGIN
        IF EXISTS (SELECT 1 FROM database_instances d WHERE d.container_id = OLD.container_id) THEN
            RETURN OLD;
        END IF;
        IF EXISTS (SELECT 1 FROM apps WHERE project_id = OLD.project_id OR container_id = OLD.container_id)
           OR EXISTS (SELECT 1 FROM sites WHERE project_id = OLD.project_id OR container_id = OLD.container_id) THEN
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

-- EXC-941 (EXC-764, R2, P2a): the org guards cover containers, and the container id is minted
-- by one SQL function that the Go store shares with the triggers.
-- Additions only: the previous binary keeps its own checks, which this keeps as they are.

-- The only function that mints a container id: prj- plus 12 lowercase base32 characters.
-- old-binary-safe: a pure function that writes nothing
CREATE OR REPLACE FUNCTION container_mint_id() RETURNS TEXT AS $$
DECLARE
    alphabet CONSTANT TEXT := 'abcdefghijklmnopqrstuvwxyz234567';
    random_bytes BYTEA := decode(replace(gen_random_uuid()::text, '-', ''), 'hex');
    -- Bytes 6 and 8 of a v4 uuid are partly fixed; these are 12 of the other 14.
    positions CONSTANT INT[] := ARRAY[0, 1, 2, 3, 4, 5, 7, 9, 10, 11, 12, 13];
    byte_index INT;
    suffix TEXT;
BEGIN
    FOREACH byte_index IN ARRAY positions LOOP
        suffix := concat(suffix, substr(alphabet, (get_byte(random_bytes, byte_index) % 32) + 1, 1));
    END LOOP;
    RETURN 'prj-' || suffix;
END;
$$ LANGUAGE plpgsql VOLATILE;

-- T1 and T2 mint through it, unchanged otherwise.
-- old-binary-safe: writes only the projects table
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

-- An org with any container left cannot be deleted, whatever the container's status or
-- deleted_at: teardown, the deletion grace period and BACKUPS_PENDING_DELETE all count. The
-- two checks the previous release makes stay as they were.
-- old-binary-safe: refuses more org deletes than before and changes no row
CREATE OR REPLACE FUNCTION refuse_org_delete_with_projects() RETURNS trigger AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM database_instances WHERE org_id = OLD.id)
       OR EXISTS (SELECT 1 FROM projects WHERE org_id = OLD.id)
       OR EXISTS (SELECT 1 FROM restore_jobs
                  WHERE org_id = OLD.id AND status = 'RUNNING' AND mode = 'new_project') THEN
        RAISE EXCEPTION 'org % still has projects', OLD.id USING ERRCODE = '23503';
    END IF;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;

-- A container belongs to an org that exists; an empty org_id stays allowed, as on database rows.
-- old-binary-safe: replaced below by the same trigger under the same name
DROP TRIGGER IF EXISTS projects_require_org ON projects;
-- old-binary-safe: refuses a container in an org that does not exist, as database rows already are
CREATE TRIGGER projects_require_org
    BEFORE INSERT ON projects
    FOR EACH ROW EXECUTE FUNCTION require_org_for_project();

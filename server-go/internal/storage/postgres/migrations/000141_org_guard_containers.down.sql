DROP TRIGGER IF EXISTS projects_require_org ON projects;

CREATE OR REPLACE FUNCTION refuse_org_delete_with_projects() RETURNS trigger AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM database_instances WHERE org_id = OLD.id)
       OR EXISTS (SELECT 1 FROM restore_jobs
                  WHERE org_id = OLD.id AND status = 'RUNNING' AND mode = 'new_project') THEN
        RAISE EXCEPTION 'org % still has projects', OLD.id USING ERRCODE = '23503';
    END IF;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;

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

DROP FUNCTION IF EXISTS container_mint_id();

-- Puts back the schema as 000157 left it: the mirror triggers, their functions and no constraints. The rows the up file deleted as

-- leftovers are not restored (restore the platform database from the backup taken before it for that), and the floor goes back to 0.

UPDATE schema_compat SET min_binary_migration = 0 WHERE min_binary_migration = 158;

ALTER TABLE database_instances DROP CONSTRAINT IF EXISTS fk_database_instances_container;

ALTER TABLE database_instances DROP CONSTRAINT IF EXISTS chk_database_instances_container_id;

ALTER TABLE abuse_suspension_apps DROP CONSTRAINT IF EXISTS fk_abuse_suspension_apps_container;

ALTER TABLE abuse_suspension_apps DROP CONSTRAINT IF EXISTS chk_abuse_suspension_apps_container_id;

ALTER TABLE app_build_attempts DROP CONSTRAINT IF EXISTS fk_app_build_attempts_container;

ALTER TABLE app_build_attempts DROP CONSTRAINT IF EXISTS chk_app_build_attempts_container_id;

ALTER TABLE app_deploys DROP CONSTRAINT IF EXISTS fk_app_deploys_container;

ALTER TABLE app_deploys DROP CONSTRAINT IF EXISTS chk_app_deploys_container_id;

ALTER TABLE app_domains DROP CONSTRAINT IF EXISTS fk_app_domains_container;

ALTER TABLE app_domains DROP CONSTRAINT IF EXISTS chk_app_domains_container_id;

ALTER TABLE app_previews DROP CONSTRAINT IF EXISTS fk_app_previews_container;

ALTER TABLE app_previews DROP CONSTRAINT IF EXISTS chk_app_previews_container_id;

ALTER TABLE app_git_connections DROP CONSTRAINT IF EXISTS fk_app_git_connections_container;

ALTER TABLE app_git_connections DROP CONSTRAINT IF EXISTS chk_app_git_connections_container_id;

ALTER TABLE apps DROP CONSTRAINT IF EXISTS fk_apps_container;

ALTER TABLE apps DROP CONSTRAINT IF EXISTS chk_apps_container_id;

ALTER TABLE credit_paused_services DROP CONSTRAINT IF EXISTS fk_credit_paused_services_container;

ALTER TABLE credit_paused_services DROP CONSTRAINT IF EXISTS chk_credit_paused_services_container_id;

ALTER TABLE log_drains DROP CONSTRAINT IF EXISTS fk_log_drains_container;

ALTER TABLE log_drains DROP CONSTRAINT IF EXISTS chk_log_drains_container_id;

ALTER TABLE project_app_network DROP CONSTRAINT IF EXISTS fk_project_app_network_container;

ALTER TABLE project_app_network DROP CONSTRAINT IF EXISTS chk_project_app_network_container_id;

ALTER TABLE project_members DROP CONSTRAINT IF EXISTS fk_project_members_container;

ALTER TABLE project_members DROP CONSTRAINT IF EXISTS chk_project_members_container_id;

ALTER TABLE site_build_visible_secrets DROP CONSTRAINT IF EXISTS fk_site_build_visible_secrets_container;

ALTER TABLE site_build_visible_secrets DROP CONSTRAINT IF EXISTS chk_site_build_visible_secrets_container_id;

ALTER TABLE site_builds DROP CONSTRAINT IF EXISTS fk_site_builds_container;

ALTER TABLE site_builds DROP CONSTRAINT IF EXISTS chk_site_builds_container_id;

ALTER TABLE site_deploy_attempts DROP CONSTRAINT IF EXISTS fk_site_deploy_attempts_container;

ALTER TABLE site_deploy_attempts DROP CONSTRAINT IF EXISTS chk_site_deploy_attempts_container_id;

ALTER TABLE site_deploy_code DROP CONSTRAINT IF EXISTS fk_site_deploy_code_container;

ALTER TABLE site_deploy_code DROP CONSTRAINT IF EXISTS chk_site_deploy_code_container_id;

ALTER TABLE site_deploy_tokens DROP CONSTRAINT IF EXISTS fk_site_deploy_tokens_container;

ALTER TABLE site_deploy_tokens DROP CONSTRAINT IF EXISTS chk_site_deploy_tokens_container_id;

ALTER TABLE site_deploys DROP CONSTRAINT IF EXISTS fk_site_deploys_container;

ALTER TABLE site_deploys DROP CONSTRAINT IF EXISTS chk_site_deploys_container_id;

ALTER TABLE site_git_connections DROP CONSTRAINT IF EXISTS fk_site_git_connections_container;

ALTER TABLE site_git_connections DROP CONSTRAINT IF EXISTS chk_site_git_connections_container_id;

ALTER TABLE site_git_states DROP CONSTRAINT IF EXISTS fk_site_git_states_container;

ALTER TABLE site_git_states DROP CONSTRAINT IF EXISTS chk_site_git_states_container_id;

ALTER TABLE site_hostnames DROP CONSTRAINT IF EXISTS fk_site_hostnames_container;

ALTER TABLE site_hostnames DROP CONSTRAINT IF EXISTS chk_site_hostnames_container_id;

ALTER TABLE site_previews DROP CONSTRAINT IF EXISTS fk_site_previews_container;

ALTER TABLE site_previews DROP CONSTRAINT IF EXISTS chk_site_previews_container_id;

ALTER TABLE site_server_visible_secrets DROP CONSTRAINT IF EXISTS fk_site_server_visible_secrets_container;

ALTER TABLE site_server_visible_secrets DROP CONSTRAINT IF EXISTS chk_site_server_visible_secrets_container_id;

ALTER TABLE sites DROP CONSTRAINT IF EXISTS fk_sites_container;

ALTER TABLE sites DROP CONSTRAINT IF EXISTS chk_sites_container_id;

DROP INDEX IF EXISTS idx_abuse_suspension_apps_container_id;

DROP INDEX IF EXISTS idx_app_build_attempts_container_id;

DROP INDEX IF EXISTS idx_app_deploys_container_id;

DROP INDEX IF EXISTS idx_app_domains_container_id;

DROP INDEX IF EXISTS idx_app_previews_container_id;

DROP INDEX IF EXISTS idx_app_git_connections_container_id;

DROP INDEX IF EXISTS idx_apps_container_id;

DROP INDEX IF EXISTS idx_credit_paused_services_container_id;

DROP INDEX IF EXISTS idx_log_drains_container_id;

DROP INDEX IF EXISTS idx_project_app_network_container_id;

DROP INDEX IF EXISTS idx_site_build_visible_secrets_container_id;

DROP INDEX IF EXISTS idx_site_builds_container_id;

DROP INDEX IF EXISTS idx_site_deploy_attempts_container_id;

DROP INDEX IF EXISTS idx_site_deploy_code_container_id;

DROP INDEX IF EXISTS idx_site_deploy_tokens_container_id;

DROP INDEX IF EXISTS idx_site_deploys_container_id;

DROP INDEX IF EXISTS idx_site_git_connections_container_id;

DROP INDEX IF EXISTS idx_site_git_states_container_id;

DROP INDEX IF EXISTS idx_site_hostnames_container_id;

DROP INDEX IF EXISTS idx_site_previews_container_id;

DROP INDEX IF EXISTS idx_site_server_visible_secrets_container_id;

DROP INDEX IF EXISTS idx_sites_container_id;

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

CREATE OR REPLACE FUNCTION fill_container_id() RETURNS trigger AS $$
DECLARE
    found TEXT;
BEGIN
    IF current_setting('excalibase.writer', true) = 'v2' OR NEW.container_id IS NOT NULL THEN
        RETURN NEW;
    END IF;
    BEGIN
        SELECT d.container_id INTO found FROM database_instances d WHERE d.project_id = NEW.project_id;
        IF found IS NULL THEN
            PERFORM container_sync_record('T4', TG_TABLE_NAME, NEW.project_id, '', 'no container for this project id: container_id stays NULL');
        ELSE
            NEW.container_id := found;
        END IF;
    EXCEPTION WHEN OTHERS THEN
        PERFORM container_sync_record('T4', TG_TABLE_NAME, NEW.project_id, SQLSTATE, SQLERRM);
    END;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION container_table_gaps() RETURNS BIGINT AS $$
    SELECT 0::bigint
        + (SELECT count(*) FROM abuse_suspension_apps t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM app_build_attempts t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM app_deploys t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM app_domains t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM app_git_connections t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM app_net_hourly t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM app_net_samples t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM apps t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM credit_paused_services t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM log_drains t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM project_app_network t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM project_log_deletions t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM project_members t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM site_build_visible_secrets t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM site_builds t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM site_deploy_attempts t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM site_deploy_code t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM site_deploy_tokens t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM site_deploys t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM site_git_connections t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM site_git_states t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM site_hostnames t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM site_previews t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM site_server_visible_secrets t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
        + (SELECT count(*) FROM sites t JOIN database_instances d ON d.project_id = t.project_id WHERE t.container_id IS NULL AND d.container_id IS NOT NULL)
$$ LANGUAGE sql STABLE;

CREATE TRIGGER dbi_t1_container_insert BEFORE INSERT ON database_instances FOR EACH ROW EXECUTE FUNCTION dbi_t1_container_insert();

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

CREATE TRIGGER dbi_t3_container_delete AFTER DELETE ON database_instances FOR EACH ROW EXECUTE FUNCTION dbi_t3_container_delete();

CREATE TRIGGER t4_container_id BEFORE INSERT ON abuse_suspension_apps FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON app_build_attempts FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON app_deploys FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON app_domains FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON app_previews FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON app_git_connections FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON app_net_hourly FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON app_net_samples FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON apps FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON credit_paused_services FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON log_drains FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON project_app_network FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON project_log_deletions FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON project_members FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON site_build_visible_secrets FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON site_builds FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON site_deploy_attempts FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON site_deploy_code FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON site_deploy_tokens FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON site_deploys FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON site_git_connections FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON site_git_states FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON site_hostnames FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON site_previews FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON site_server_visible_secrets FOR EACH ROW EXECUTE FUNCTION fill_container_id();

CREATE TRIGGER t4_container_id BEFORE INSERT ON sites FOR EACH ROW EXECUTE FUNCTION fill_container_id();

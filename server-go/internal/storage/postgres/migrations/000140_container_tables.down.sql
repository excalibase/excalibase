-- Reverses P1b. The T3 function goes back to finding apps and sites by project_id only.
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

ALTER TABLE sites DROP COLUMN IF EXISTS cors_database_id;
DROP FUNCTION IF EXISTS container_table_gaps();
DROP TRIGGER IF EXISTS t4_container_id ON abuse_suspension_apps;
DROP TRIGGER IF EXISTS t4_container_id ON app_build_attempts;
DROP TRIGGER IF EXISTS t4_container_id ON app_deploys;
DROP TRIGGER IF EXISTS t4_container_id ON app_domains;
DROP TRIGGER IF EXISTS t4_container_id ON app_git_connections;
DROP TRIGGER IF EXISTS t4_container_id ON app_net_hourly;
DROP TRIGGER IF EXISTS t4_container_id ON app_net_samples;
DROP TRIGGER IF EXISTS t4_container_id ON apps;
DROP TRIGGER IF EXISTS t4_container_id ON credit_paused_services;
DROP TRIGGER IF EXISTS t4_container_id ON host_log_budget;
DROP TRIGGER IF EXISTS t4_container_id ON host_log_cursors;
DROP TRIGGER IF EXISTS t4_container_id ON log_drains;
DROP TRIGGER IF EXISTS t4_container_id ON project_app_network;
DROP TRIGGER IF EXISTS t4_container_id ON project_log_deletions;
DROP TRIGGER IF EXISTS t4_container_id ON project_members;
DROP TRIGGER IF EXISTS t4_container_id ON site_build_visible_secrets;
DROP TRIGGER IF EXISTS t4_container_id ON site_builds;
DROP TRIGGER IF EXISTS t4_container_id ON site_deploy_attempts;
DROP TRIGGER IF EXISTS t4_container_id ON site_deploy_code;
DROP TRIGGER IF EXISTS t4_container_id ON site_deploy_tokens;
DROP TRIGGER IF EXISTS t4_container_id ON site_deploys;
DROP TRIGGER IF EXISTS t4_container_id ON site_git_connections;
DROP TRIGGER IF EXISTS t4_container_id ON site_git_states;
DROP TRIGGER IF EXISTS t4_container_id ON site_hostnames;
DROP TRIGGER IF EXISTS t4_container_id ON site_previews;
DROP TRIGGER IF EXISTS t4_container_id ON site_server_visible_secrets;
DROP TRIGGER IF EXISTS t4_container_id ON sites;
DROP FUNCTION IF EXISTS fill_container_id();
ALTER TABLE abuse_suspension_apps DROP COLUMN IF EXISTS container_id;
ALTER TABLE app_build_attempts DROP COLUMN IF EXISTS container_id;
ALTER TABLE app_deploys DROP COLUMN IF EXISTS container_id;
ALTER TABLE app_domains DROP COLUMN IF EXISTS container_id;
ALTER TABLE app_git_connections DROP COLUMN IF EXISTS container_id;
ALTER TABLE app_net_hourly DROP COLUMN IF EXISTS container_id;
ALTER TABLE app_net_samples DROP COLUMN IF EXISTS container_id;
ALTER TABLE apps DROP COLUMN IF EXISTS container_id;
ALTER TABLE credit_paused_services DROP COLUMN IF EXISTS container_id;
ALTER TABLE host_log_budget DROP COLUMN IF EXISTS container_id;
ALTER TABLE host_log_cursors DROP COLUMN IF EXISTS project_container_id;
ALTER TABLE log_drains DROP COLUMN IF EXISTS container_id;
ALTER TABLE project_app_network DROP COLUMN IF EXISTS container_id;
ALTER TABLE project_log_deletions DROP COLUMN IF EXISTS container_id;
ALTER TABLE project_members DROP COLUMN IF EXISTS container_id;
ALTER TABLE site_build_visible_secrets DROP COLUMN IF EXISTS container_id;
ALTER TABLE site_builds DROP COLUMN IF EXISTS container_id;
ALTER TABLE site_deploy_attempts DROP COLUMN IF EXISTS container_id;
ALTER TABLE site_deploy_code DROP COLUMN IF EXISTS container_id;
ALTER TABLE site_deploy_tokens DROP COLUMN IF EXISTS container_id;
ALTER TABLE site_deploys DROP COLUMN IF EXISTS container_id;
ALTER TABLE site_git_connections DROP COLUMN IF EXISTS container_id;
ALTER TABLE site_git_states DROP COLUMN IF EXISTS container_id;
ALTER TABLE site_hostnames DROP COLUMN IF EXISTS container_id;
ALTER TABLE site_previews DROP COLUMN IF EXISTS container_id;
ALTER TABLE site_server_visible_secrets DROP COLUMN IF EXISTS container_id;
ALTER TABLE sites DROP COLUMN IF EXISTS container_id;

-- EXC-945 (EXC-764 P6, R4 contract): every container-level table points at its container for real.
-- The mirror triggers P1 to P5 added are dropped, container_id becomes NOT NULL on all 24 tables
-- (database_instances and the 23 container-level ones; the two network sample tables stay as they are, see
-- below), and each gets a foreign key to projects
-- ON DELETE RESTRICT. app_net_samples and app_net_hourly keep a nullable container_id with no key: they are abuse
-- evidence that outlives its project, and a key would delete it with the project. The previous release cannot
-- run on this schema, so the floor is raised.
-- Rollback is only a restore of the platform database taken before this file (runbook p6-contract).
--
-- One transaction, in this order: lock, refuse, fill, delete leftovers, index, drop triggers, constrain.
-- The constraints go in NOT VALID here (new writes obey them at once) and are validated in 000159, which
-- scans without blocking writes. Nothing here guesses: a row that cannot be resolved by the plan's two
-- rules (its database's container, then the container made for its project id) is refused or counted.

-- contract-step: fail fast instead of queueing behind a long transaction and holding every write behind this file
SET LOCAL lock_timeout = '10s';

-- contract-step: block writers for this file's checks, so no row slips in between the checks and the constraints
LOCK TABLE projects, database_instances, abuse_suspension_apps, app_build_attempts, app_deploys, app_domains, app_previews, app_git_connections, app_net_hourly, app_net_samples, apps, credit_paused_services, log_drains, project_app_network, project_log_deletions, project_members, site_build_visible_secrets, site_builds, site_deploy_attempts, site_deploy_code, site_deploy_tokens, site_deploys, site_git_connections, site_git_states, site_hostnames, site_previews, site_server_visible_secrets, sites IN SHARE ROW EXCLUSIVE MODE;

-- Refuse: a database row with no container (NULL or missing) is never guessed or minted here.
-- contract-step: refuses to run, and changes nothing, when a database row has no container
DO $$
DECLARE
    missing BIGINT;
    sample TEXT;
BEGIN
    SELECT count(*) INTO missing FROM database_instances d
    WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = d.container_id);
    IF missing > 0 THEN
        SELECT string_agg(project_id, ', ' ORDER BY project_id) INTO sample FROM (
            SELECT d.project_id FROM database_instances d
            WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = d.container_id)
            ORDER BY d.project_id LIMIT 20) first_rows;
        RAISE EXCEPTION 'R4 refused: % database rows have no container (first: %). Nothing was changed. See the p6-contract runbook.', missing, sample
            USING ERRCODE = '23502';
    END IF;
END $$;

-- Fill: a row without a container gets its database's container, then the container made for its project id.

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE abuse_suspension_apps t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE abuse_suspension_apps t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE app_build_attempts t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE app_build_attempts t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE app_deploys t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE app_deploys t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE app_domains t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE app_domains t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE app_previews t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE app_previews t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE app_git_connections t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE app_git_connections t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE app_net_hourly t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE app_net_hourly t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE app_net_samples t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE app_net_samples t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE apps t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE apps t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE credit_paused_services t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE credit_paused_services t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE log_drains t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE log_drains t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE project_app_network t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE project_app_network t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE project_log_deletions t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE project_log_deletions t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE project_members t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE project_members t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE site_build_visible_secrets t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE site_build_visible_secrets t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE site_builds t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE site_builds t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE site_deploy_attempts t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE site_deploy_attempts t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id: a preview budget row is keyed '<project id>/previews', so it takes its project's container
UPDATE site_deploy_attempts t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id || '/previews' AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE site_deploy_code t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE site_deploy_code t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE site_deploy_tokens t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE site_deploy_tokens t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE site_deploys t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE site_deploys t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE site_git_connections t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE site_git_connections t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE site_git_states t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE site_git_states t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE site_hostnames t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE site_hostnames t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE site_previews t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE site_previews t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE site_server_visible_secrets t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE site_server_visible_secrets t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- contract-step: fills only container_id, from the database row of the same project id
UPDATE sites t SET container_id = d.container_id FROM database_instances d WHERE t.project_id = d.project_id AND t.container_id IS NULL;
-- contract-step: fills only container_id, from the container made for the project id
UPDATE sites t SET container_id = p.id FROM projects p WHERE p.legacy_id = t.project_id AND t.container_id IS NULL;

-- Refuse: running apps and sites are never deleted and never guessed.
-- contract-step: refuses to run, and changes nothing, when an app or a site has no container
DO $$
DECLARE
    unresolved BIGINT;
    sample TEXT;
    refusal TEXT := '';
BEGIN
    SELECT count(*) INTO unresolved FROM apps t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id);
    IF unresolved > 0 THEN
        SELECT string_agg(named, ', ' ORDER BY named) INTO sample FROM (
            SELECT t.project_id || '/' || t.id AS named FROM apps t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id)
            ORDER BY 1 LIMIT 20) first_rows;
        refusal := refusal || format(' %s rows of apps have no container (first: %s).', unresolved, sample);
    END IF;
    SELECT count(*) INTO unresolved FROM sites t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id);
    IF unresolved > 0 THEN
        SELECT string_agg(named, ', ' ORDER BY named) INTO sample FROM (
            SELECT t.project_id || '/' || t.id AS named FROM sites t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id)
            ORDER BY 1 LIMIT 20) first_rows;
        refusal := refusal || format(' %s rows of sites have no container (first: %s).', unresolved, sample);
    END IF;
    IF refusal <> '' THEN
        RAISE EXCEPTION 'R4 refused:% Nothing was changed. See the p6-contract runbook.', refusal USING ERRCODE = '23502';
    END IF;
END $$;

-- Delete: rows of a project that is gone (T3 left them behind by design) have no container to point at.
-- Each count is kept as a resolved info row in container_sync_errors, so it is read, never lost.

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM abuse_suspension_apps t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'abuse_suspension_apps', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM app_build_attempts t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'app_build_attempts', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM app_deploys t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'app_deploys', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM app_domains t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'app_domains', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM app_previews t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'app_previews', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM app_git_connections t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'app_git_connections', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM credit_paused_services t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'credit_paused_services', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM log_drains t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'log_drains', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM project_app_network t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'project_app_network', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM project_members t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'project_members', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM site_build_visible_secrets t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'site_build_visible_secrets', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM site_builds t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'site_builds', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM site_deploy_attempts t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'site_deploy_attempts', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM site_deploy_code t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'site_deploy_code', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM site_deploy_tokens t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'site_deploy_tokens', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM site_deploys t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'site_deploys', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM site_git_connections t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'site_git_connections', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM site_git_states t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'site_git_states', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM site_hostnames t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'site_hostnames', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM site_previews t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'site_previews', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- contract-step: deletes the leftover rows of removed projects and records how many
WITH removed AS (DELETE FROM site_server_visible_secrets t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) RETURNING 1)
INSERT INTO container_sync_errors (trigger_name, table_name, message, level, resolved_at)
SELECT 'R4', 'site_server_visible_secrets', 'R4 deleted ' || count(*) || ' rows that named no container', 'info', now() FROM removed HAVING count(*) > 0;

-- Index: a foreign key without an index on the referencing column makes every container delete scan the table.
CREATE INDEX IF NOT EXISTS idx_abuse_suspension_apps_container_id ON abuse_suspension_apps (container_id);
CREATE INDEX IF NOT EXISTS idx_app_build_attempts_container_id ON app_build_attempts (container_id);
CREATE INDEX IF NOT EXISTS idx_app_deploys_container_id ON app_deploys (container_id);
CREATE INDEX IF NOT EXISTS idx_app_domains_container_id ON app_domains (container_id);
CREATE INDEX IF NOT EXISTS idx_app_previews_container_id ON app_previews (container_id);
CREATE INDEX IF NOT EXISTS idx_app_git_connections_container_id ON app_git_connections (container_id);
CREATE INDEX IF NOT EXISTS idx_apps_container_id ON apps (container_id);
CREATE INDEX IF NOT EXISTS idx_credit_paused_services_container_id ON credit_paused_services (container_id);
CREATE INDEX IF NOT EXISTS idx_log_drains_container_id ON log_drains (container_id);
CREATE INDEX IF NOT EXISTS idx_project_app_network_container_id ON project_app_network (container_id);
CREATE INDEX IF NOT EXISTS idx_site_build_visible_secrets_container_id ON site_build_visible_secrets (container_id);
CREATE INDEX IF NOT EXISTS idx_site_builds_container_id ON site_builds (container_id);
CREATE INDEX IF NOT EXISTS idx_site_deploy_attempts_container_id ON site_deploy_attempts (container_id);
CREATE INDEX IF NOT EXISTS idx_site_deploy_code_container_id ON site_deploy_code (container_id);
CREATE INDEX IF NOT EXISTS idx_site_deploy_tokens_container_id ON site_deploy_tokens (container_id);
CREATE INDEX IF NOT EXISTS idx_site_deploys_container_id ON site_deploys (container_id);
CREATE INDEX IF NOT EXISTS idx_site_git_connections_container_id ON site_git_connections (container_id);
CREATE INDEX IF NOT EXISTS idx_site_git_states_container_id ON site_git_states (container_id);
CREATE INDEX IF NOT EXISTS idx_site_hostnames_container_id ON site_hostnames (container_id);
CREATE INDEX IF NOT EXISTS idx_site_previews_container_id ON site_previews (container_id);
CREATE INDEX IF NOT EXISTS idx_site_server_visible_secrets_container_id ON site_server_visible_secrets (container_id);
CREATE INDEX IF NOT EXISTS idx_sites_container_id ON sites (container_id);

-- Dropping a trigger and adding a check take ACCESS EXCLUSIVE; take every table in one statement so this file always asks in the same order (a reader that touches two of these tables in the other order can still deadlock with it: the file then rolls back whole, and a retry works).
-- contract-step: takes the last locks of this file in one statement, in one fixed order
LOCK TABLE projects, database_instances, abuse_suspension_apps, app_build_attempts, app_deploys, app_domains, app_previews, app_git_connections, app_net_hourly, app_net_samples, apps, credit_paused_services, log_drains, project_app_network, project_log_deletions, project_members, site_build_visible_secrets, site_builds, site_deploy_attempts, site_deploy_code, site_deploy_tokens, site_deploys, site_git_connections, site_git_states, site_hostnames, site_previews, site_server_visible_secrets, sites IN ACCESS EXCLUSIVE MODE;

-- Drop the mirror triggers and the functions only they used.
-- contract-step: the container is written by the code now, not mirrored
DROP TRIGGER IF EXISTS dbi_t1_container_insert ON database_instances;
-- contract-step: the container is written by the code now, not mirrored
DROP TRIGGER IF EXISTS dbi_t2_container_update ON database_instances;
-- contract-step: the container is written by the code now, not mirrored
DROP TRIGGER IF EXISTS dbi_t3_container_delete ON database_instances;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON abuse_suspension_apps;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON app_build_attempts;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON app_deploys;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON app_domains;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON app_previews;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON app_git_connections;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON app_net_hourly;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON app_net_samples;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON apps;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON credit_paused_services;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON log_drains;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON project_app_network;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON project_log_deletions;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON project_members;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON site_build_visible_secrets;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON site_builds;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON site_deploy_attempts;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON site_deploy_code;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON site_deploy_tokens;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON site_deploys;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON site_git_connections;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON site_git_states;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON site_hostnames;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON site_previews;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON site_server_visible_secrets;
-- contract-step: the container id is written by the code now, not filled
DROP TRIGGER IF EXISTS t4_container_id ON sites;
-- contract-step: only the dropped triggers called it
DROP FUNCTION IF EXISTS dbi_t1_container_insert();
-- contract-step: only the dropped triggers called it
DROP FUNCTION IF EXISTS dbi_t2_container_update();
-- contract-step: only the dropped triggers called it
DROP FUNCTION IF EXISTS dbi_t3_container_delete();
-- contract-step: only the dropped triggers called it
DROP FUNCTION IF EXISTS fill_container_id();
-- contract-step: only the dropped triggers called it
DROP FUNCTION IF EXISTS container_table_gaps();
-- contract-step: only the dropped triggers called it
DROP FUNCTION IF EXISTS dbi_ensure_container(database_instances);
-- contract-step: only the dropped triggers called it
DROP FUNCTION IF EXISTS container_sync_record(TEXT, TEXT, TEXT, TEXT, TEXT, TEXT);

-- Constrain: NOT VALID, so the lock is short and new writes are checked now; the next file validates.
-- contract-step: a container-level row names its container
ALTER TABLE database_instances ADD CONSTRAINT fk_database_instances_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE database_instances ADD CONSTRAINT chk_database_instances_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE abuse_suspension_apps ADD CONSTRAINT fk_abuse_suspension_apps_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE abuse_suspension_apps ADD CONSTRAINT chk_abuse_suspension_apps_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE app_build_attempts ADD CONSTRAINT fk_app_build_attempts_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE app_build_attempts ADD CONSTRAINT chk_app_build_attempts_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE app_deploys ADD CONSTRAINT fk_app_deploys_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE app_deploys ADD CONSTRAINT chk_app_deploys_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE app_domains ADD CONSTRAINT fk_app_domains_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE app_domains ADD CONSTRAINT chk_app_domains_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE app_previews ADD CONSTRAINT fk_app_previews_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE app_previews ADD CONSTRAINT chk_app_previews_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE app_git_connections ADD CONSTRAINT fk_app_git_connections_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE app_git_connections ADD CONSTRAINT chk_app_git_connections_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE apps ADD CONSTRAINT fk_apps_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE apps ADD CONSTRAINT chk_apps_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE credit_paused_services ADD CONSTRAINT fk_credit_paused_services_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE credit_paused_services ADD CONSTRAINT chk_credit_paused_services_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE log_drains ADD CONSTRAINT fk_log_drains_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE log_drains ADD CONSTRAINT chk_log_drains_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE project_app_network ADD CONSTRAINT fk_project_app_network_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE project_app_network ADD CONSTRAINT chk_project_app_network_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE project_members ADD CONSTRAINT fk_project_members_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE project_members ADD CONSTRAINT chk_project_members_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE site_build_visible_secrets ADD CONSTRAINT fk_site_build_visible_secrets_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE site_build_visible_secrets ADD CONSTRAINT chk_site_build_visible_secrets_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE site_builds ADD CONSTRAINT fk_site_builds_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE site_builds ADD CONSTRAINT chk_site_builds_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE site_deploy_attempts ADD CONSTRAINT fk_site_deploy_attempts_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE site_deploy_attempts ADD CONSTRAINT chk_site_deploy_attempts_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE site_deploy_code ADD CONSTRAINT fk_site_deploy_code_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE site_deploy_code ADD CONSTRAINT chk_site_deploy_code_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE site_deploy_tokens ADD CONSTRAINT fk_site_deploy_tokens_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE site_deploy_tokens ADD CONSTRAINT chk_site_deploy_tokens_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE site_deploys ADD CONSTRAINT fk_site_deploys_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE site_deploys ADD CONSTRAINT chk_site_deploys_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE site_git_connections ADD CONSTRAINT fk_site_git_connections_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE site_git_connections ADD CONSTRAINT chk_site_git_connections_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE site_git_states ADD CONSTRAINT fk_site_git_states_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE site_git_states ADD CONSTRAINT chk_site_git_states_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE site_hostnames ADD CONSTRAINT fk_site_hostnames_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE site_hostnames ADD CONSTRAINT chk_site_hostnames_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE site_previews ADD CONSTRAINT fk_site_previews_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE site_previews ADD CONSTRAINT chk_site_previews_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE site_server_visible_secrets ADD CONSTRAINT fk_site_server_visible_secrets_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE site_server_visible_secrets ADD CONSTRAINT chk_site_server_visible_secrets_container_id CHECK (container_id IS NOT NULL) NOT VALID;
-- contract-step: a container-level row names its container
ALTER TABLE sites ADD CONSTRAINT fk_sites_container FOREIGN KEY (container_id) REFERENCES projects (id) ON DELETE RESTRICT NOT VALID;
-- contract-step: a container-level row names its container (becomes NOT NULL in the next file)
ALTER TABLE sites ADD CONSTRAINT chk_sites_container_id CHECK (container_id IS NOT NULL) NOT VALID;

-- contract-step: raise the floor, the previous release writes rows without a container id and reads the dropped mirrors
INSERT INTO schema_compat (min_binary_migration) VALUES (158)
  ON CONFLICT (id) DO UPDATE SET min_binary_migration =
  GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration);

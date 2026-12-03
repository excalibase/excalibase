-- EXC-945 (EXC-764 P6): validate what 000163 added NOT VALID, then make container_id NOT NULL.
-- VALIDATE CONSTRAINT takes a lock that lets writes through, so the scans block nothing. SET NOT NULL
-- then finds the validated CHECK and skips its own scan (PostgreSQL 12 and later); the CHECK goes after.
-- The statements that need a strong lock come last, so it is held for as short a time as possible.

-- contract-step: fail fast instead of queueing behind a long transaction
SET LOCAL lock_timeout = '10s';

-- contract-step: validate the foreign key without blocking writes
ALTER TABLE database_instances VALIDATE CONSTRAINT fk_database_instances_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE abuse_suspension_apps VALIDATE CONSTRAINT fk_abuse_suspension_apps_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE app_build_attempts VALIDATE CONSTRAINT fk_app_build_attempts_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE app_deploys VALIDATE CONSTRAINT fk_app_deploys_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE app_domains VALIDATE CONSTRAINT fk_app_domains_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE app_git_connections VALIDATE CONSTRAINT fk_app_git_connections_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE apps VALIDATE CONSTRAINT fk_apps_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE credit_paused_services VALIDATE CONSTRAINT fk_credit_paused_services_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE log_drains VALIDATE CONSTRAINT fk_log_drains_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE project_app_network VALIDATE CONSTRAINT fk_project_app_network_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE project_log_deletions VALIDATE CONSTRAINT fk_project_log_deletions_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE project_members VALIDATE CONSTRAINT fk_project_members_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE site_build_visible_secrets VALIDATE CONSTRAINT fk_site_build_visible_secrets_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE site_builds VALIDATE CONSTRAINT fk_site_builds_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE site_deploy_attempts VALIDATE CONSTRAINT fk_site_deploy_attempts_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE site_deploy_code VALIDATE CONSTRAINT fk_site_deploy_code_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE site_deploy_tokens VALIDATE CONSTRAINT fk_site_deploy_tokens_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE site_deploys VALIDATE CONSTRAINT fk_site_deploys_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE site_git_connections VALIDATE CONSTRAINT fk_site_git_connections_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE site_git_states VALIDATE CONSTRAINT fk_site_git_states_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE site_hostnames VALIDATE CONSTRAINT fk_site_hostnames_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE site_previews VALIDATE CONSTRAINT fk_site_previews_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE site_server_visible_secrets VALIDATE CONSTRAINT fk_site_server_visible_secrets_container;
-- contract-step: validate the foreign key without blocking writes
ALTER TABLE sites VALIDATE CONSTRAINT fk_sites_container;
-- contract-step: validate the check without blocking writes
ALTER TABLE database_instances VALIDATE CONSTRAINT chk_database_instances_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE abuse_suspension_apps VALIDATE CONSTRAINT chk_abuse_suspension_apps_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE app_build_attempts VALIDATE CONSTRAINT chk_app_build_attempts_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE app_deploys VALIDATE CONSTRAINT chk_app_deploys_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE app_domains VALIDATE CONSTRAINT chk_app_domains_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE app_git_connections VALIDATE CONSTRAINT chk_app_git_connections_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE apps VALIDATE CONSTRAINT chk_apps_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE credit_paused_services VALIDATE CONSTRAINT chk_credit_paused_services_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE log_drains VALIDATE CONSTRAINT chk_log_drains_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE project_app_network VALIDATE CONSTRAINT chk_project_app_network_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE project_log_deletions VALIDATE CONSTRAINT chk_project_log_deletions_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE project_members VALIDATE CONSTRAINT chk_project_members_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE site_build_visible_secrets VALIDATE CONSTRAINT chk_site_build_visible_secrets_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE site_builds VALIDATE CONSTRAINT chk_site_builds_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE site_deploy_attempts VALIDATE CONSTRAINT chk_site_deploy_attempts_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE site_deploy_code VALIDATE CONSTRAINT chk_site_deploy_code_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE site_deploy_tokens VALIDATE CONSTRAINT chk_site_deploy_tokens_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE site_deploys VALIDATE CONSTRAINT chk_site_deploys_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE site_git_connections VALIDATE CONSTRAINT chk_site_git_connections_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE site_git_states VALIDATE CONSTRAINT chk_site_git_states_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE site_hostnames VALIDATE CONSTRAINT chk_site_hostnames_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE site_previews VALIDATE CONSTRAINT chk_site_previews_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE site_server_visible_secrets VALIDATE CONSTRAINT chk_site_server_visible_secrets_container_id;
-- contract-step: validate the check without blocking writes
ALTER TABLE sites VALIDATE CONSTRAINT chk_sites_container_id;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE database_instances ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE abuse_suspension_apps ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE app_build_attempts ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE app_deploys ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE app_domains ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE app_git_connections ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE apps ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE credit_paused_services ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE log_drains ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE project_app_network ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE project_log_deletions ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE project_members ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE site_build_visible_secrets ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE site_builds ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE site_deploy_attempts ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE site_deploy_code ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE site_deploy_tokens ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE site_deploys ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE site_git_connections ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE site_git_states ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE site_hostnames ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE site_previews ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE site_server_visible_secrets ALTER COLUMN container_id SET NOT NULL;
-- contract-step: the validated check makes this a catalog change, no scan
ALTER TABLE sites ALTER COLUMN container_id SET NOT NULL;
-- contract-step: NOT NULL replaces the check
ALTER TABLE database_instances DROP CONSTRAINT chk_database_instances_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE abuse_suspension_apps DROP CONSTRAINT chk_abuse_suspension_apps_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE app_build_attempts DROP CONSTRAINT chk_app_build_attempts_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE app_deploys DROP CONSTRAINT chk_app_deploys_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE app_domains DROP CONSTRAINT chk_app_domains_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE app_git_connections DROP CONSTRAINT chk_app_git_connections_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE apps DROP CONSTRAINT chk_apps_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE credit_paused_services DROP CONSTRAINT chk_credit_paused_services_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE log_drains DROP CONSTRAINT chk_log_drains_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE project_app_network DROP CONSTRAINT chk_project_app_network_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE project_log_deletions DROP CONSTRAINT chk_project_log_deletions_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE project_members DROP CONSTRAINT chk_project_members_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE site_build_visible_secrets DROP CONSTRAINT chk_site_build_visible_secrets_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE site_builds DROP CONSTRAINT chk_site_builds_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE site_deploy_attempts DROP CONSTRAINT chk_site_deploy_attempts_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE site_deploy_code DROP CONSTRAINT chk_site_deploy_code_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE site_deploy_tokens DROP CONSTRAINT chk_site_deploy_tokens_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE site_deploys DROP CONSTRAINT chk_site_deploys_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE site_git_connections DROP CONSTRAINT chk_site_git_connections_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE site_git_states DROP CONSTRAINT chk_site_git_states_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE site_hostnames DROP CONSTRAINT chk_site_hostnames_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE site_previews DROP CONSTRAINT chk_site_previews_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE site_server_visible_secrets DROP CONSTRAINT chk_site_server_visible_secrets_container_id;
-- contract-step: NOT NULL replaces the check
ALTER TABLE sites DROP CONSTRAINT chk_sites_container_id;

-- contract-step: the floor stays where 000163 put it: the previous release cannot run without the mirrors
INSERT INTO schema_compat (min_binary_migration) VALUES (163)
  ON CONFLICT (id) DO UPDATE SET min_binary_migration =
  GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration);

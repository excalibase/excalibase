package postgres

import "sort"

// ProjectIDScope says what a table that carries project_id is keyed by once a
// project becomes a container of databases (ADR 0047, plan section 2).
type ProjectIDScope string

const (
	// ScopeDatabase tables stay on the database id.
	ScopeDatabase ProjectIDScope = "database"
	// ScopeContainer tables gain container_id.
	ScopeContainer ProjectIDScope = "container"
	// ScopeOwner tables are owner or observability records: project_id stays a label.
	ScopeOwner ProjectIDScope = "owner"
	// ScopeCredential is access_tokens: bound to one id by string.
	ScopeCredential ProjectIDScope = "credential"
)

// ProjectIDTables classifies every table with a project_id column. A table
// missing here fails TestEveryProjectIdTableIsClassified, so a new one is
// classified when it is added.
var ProjectIDTables = map[string]ProjectIDScope{
	// Database-level: stay on the database id. Storage and edge functions are here because end users are verified per database.
	"api_permissions":                   ScopeDatabase,
	"backup_records":                    ScopeDatabase,
	"backfill_jobs":                     ScopeDatabase,
	"backup_schedules":                  ScopeDatabase,
	"due_work":                          ScopeDatabase,
	"database_endpoint_allowed_sources": ScopeDatabase,
	"database_endpoint_bans":            ScopeDatabase,
	"database_endpoints":                ScopeDatabase,
	"retry_attempts":                    ScopeDatabase,
	"database_ipv6_addresses":           ScopeDatabase,
	"database_instances":                ScopeDatabase,
	"database_major_upgrades":           ScopeDatabase,
	"database_metrics":                  ScopeDatabase,
	"edge_function_settings":            ScopeDatabase,
	"edge_functions":                    ScopeDatabase,
	"edge_shared_files":                 ScopeDatabase,
	"function_permissions":              ScopeDatabase,
	"function_turns":                    ScopeDatabase,
	"maintenance_choices":               ScopeDatabase,
	"maintenance_skips":                 ScopeDatabase,
	"maintenance_updates":               ScopeDatabase,
	"migration_history_records":         ScopeDatabase,
	"project_ssh_tunnel":                ScopeDatabase,
	"migration_records":                 ScopeDatabase,
	"nats_credentials":                  ScopeDatabase,
	"pending_session_ends":              ScopeDatabase,
	"permission_versions":               ScopeDatabase,
	"project_activity":                  ScopeDatabase,
	"project_auth_hook_secrets":         ScopeDatabase,
	"project_auth_hooks":                ScopeDatabase,
	"project_auth_providers":            ScopeDatabase,
	"project_auth_settings":             ScopeDatabase,
	"project_cors_settings":             ScopeDatabase,
	"project_database_work":             ScopeDatabase,
	"request_metric_totals":             ScopeDatabase,
	"request_metrics":                   ScopeDatabase,
	"retained_backups":                  ScopeDatabase,
	"serverless_waker_routes":           ScopeDatabase,
	"sign_in_mail_sends":                ScopeDatabase,
	"storage_buckets":                   ScopeDatabase,
	"storage_quota":                     ScopeDatabase,
	"storage_s3_keys":                   ScopeDatabase,
	"tracked_functions":                 ScopeDatabase,
	"workflows":                         ScopeDatabase,
	"workflow_attempts":                 ScopeDatabase,
	"workflow_executions":               ScopeDatabase,
	"workflow_revisions":                ScopeDatabase,
	"workflow_state_history":            ScopeDatabase,
	"workflow_task_runs":                ScopeDatabase,
	"workflow_trigger_sync":             ScopeDatabase,
	"workflow_triggers":                 ScopeDatabase,
	// Container-level: gain container_id.
	"abuse_suspension_apps":       ScopeContainer,
	"app_build_attempts":          ScopeContainer,
	"app_deploys":                 ScopeContainer,
	"app_domains":                 ScopeContainer,
	"app_git_connections":         ScopeContainer,
	"app_net_hourly":              ScopeContainer,
	"app_net_samples":             ScopeContainer,
	"app_previews":                ScopeContainer,
	"apps":                        ScopeContainer,
	"app_secret_reap_marks":       ScopeOwner,
	"credit_paused_services":      ScopeContainer,
	"host_log_budget":             ScopeDatabase,
	"host_log_cursors":            ScopeDatabase,
	"log_drains":                  ScopeContainer,
	"project_app_network":         ScopeContainer,
	"project_log_deletions":       ScopeContainer,
	"project_members":             ScopeContainer,
	"site_build_visible_secrets":  ScopeContainer,
	"site_builds":                 ScopeContainer,
	"site_deploy_attempts":        ScopeContainer,
	"site_deploy_code":            ScopeContainer,
	"site_deploy_tokens":          ScopeContainer,
	"site_deploys":                ScopeContainer,
	"site_git_connections":        ScopeContainer,
	"site_git_states":             ScopeContainer,
	"site_hostnames":              ScopeContainer,
	"site_previews":               ScopeContainer,
	"site_server_visible_secrets": ScopeContainer,
	"sites":                       ScopeContainer,
	// Owner and observability: project_id is only a label, no container_id.
	"abuse_review":         ScopeOwner,
	"alerts":               ScopeOwner,
	"audit_log":            ScopeOwner,
	"project_audit":        ScopeOwner,
	"container_metrics":    ScopeOwner,
	"egress_caps":          ScopeOwner,
	"app_surge_windows":    ScopeOwner, // billed time with its org on the row; outlives the app so no time goes unbilled
	"member_grants":        ScopeOwner, // who gave which membership or role (EXC-988): a record the undo lists, kept with the org's history; project_id is only a label
	"sdk_keys_made":        ScopeOwner, // who made each SDK key (EXC-988): a pending revoke must outlive the project to be retried, and auth's 404 for a gone key clears it
	"mcp_confirmations":    ScopeOwner, // a five-minute token naming the project it would delete from; never a container row
	"serverless_state_log": ScopeOwner, // sleep and wake history (EXC-996) the credit meter bills compute from; billed time outlives the project
	"ssh_tunnel_sessions":  ScopeOwner, // tunnel audit history (EXC-966); outlives the project, kept 90 days
	// Credential: a token bound to one id by string.
	"access_tokens": ScopeCredential,
}

// historyTables are container-level but keep their rows when the project is gone: network samples are
// abuse evidence (owner and tier sit on the row for that); a queued log deletion outlives its project because Loki finishes
// it up to a day after the delete and the worker goes by project id. Their container_id is nullable and has no key.
var historyTables = map[string]bool{"app_net_samples": true, "app_net_hourly": true, "project_log_deletions": true}

// ConstrainedContainerTables lists the container-level tables whose container_id is NOT NULL and keyed (P6): all but the history tables.
func ConstrainedContainerTables() []string {
	var tables []string
	for _, table := range append(ContainerTables(), LaterContainerTables()...) {
		if !historyTables[table] {
			tables = append(tables, table)
		}
	}
	return tables
}

// laterContainerTables are container-level tables made after migration 000140 ran its generator. Each
// carries its own container_id column and T4 trigger in its own migration, and the generator leaves it out.
var laterContainerTables = map[string]bool{
	"app_previews": true, // 000154
}

// ContainerTables lists the container-level tables 000140 covers, sorted.
func ContainerTables() []string {
	return containerTablesWhere(func(table string) bool { return !laterContainerTables[table] })
}

// LaterContainerTables lists the container-level tables made after 000140, sorted.
func LaterContainerTables() []string {
	return containerTablesWhere(func(table string) bool { return laterContainerTables[table] })
}

func containerTablesWhere(keep func(table string) bool) []string {
	var tables []string
	for table, scope := range ProjectIDTables {
		if scope == ScopeContainer && keep(table) {
			tables = append(tables, table)
		}
	}
	sort.Strings(tables)
	return tables
}

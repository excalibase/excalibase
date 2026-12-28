package postgres

// projectOwnedTables hold a project's configuration, grants and credentials.
// They are keyed by project_id without a foreign key, so removing the
// project row alone would leave them behind — settings and credentials naming a
// project id that a later project could be issued. Delete clears them in the
// same transaction as the row, so the project is gone or it is not.
//
// Deliberately excluded: the history tables (database_metrics, alerts,
// backup_records, migration_records, restore_jobs, audit_log), which record
// what happened rather than what the project can do.
var projectOwnedTables = []projectOwnedTable{
	{"project_cors_settings", `DELETE FROM project_cors_settings WHERE project_id = $1`},
	{"project_ssh_tunnel", `DELETE FROM project_ssh_tunnel WHERE project_id = $1`},
	{"project_app_network", `DELETE FROM project_app_network WHERE project_id = $1`},
	{"edge_function_settings", `DELETE FROM edge_function_settings WHERE project_id = $1`},
	{"edge_functions", `DELETE FROM edge_functions WHERE project_id = $1`},
	{"edge_shared_files", `DELETE FROM edge_shared_files WHERE project_id = $1`},
	{"backup_schedules", `DELETE FROM backup_schedules WHERE project_id = $1`},
	{"due_work", `DELETE FROM due_work WHERE project_id = $1`},
	{"nats_credentials", `DELETE FROM nats_credentials WHERE project_id = $1`},
	{"storage_buckets", `DELETE FROM storage_buckets WHERE project_id = $1`}, // storage_objects cascade from these
	{"storage_quota", `DELETE FROM storage_quota WHERE project_id = $1`},
	{"access_tokens", `DELETE FROM access_tokens WHERE project_id = $1`},
	// Running counters, not history: a later project with this id starts from zero.
	{"request_metric_totals", `DELETE FROM request_metric_totals WHERE project_id = $1`},
	{"log_drains", `DELETE FROM log_drains WHERE project_id = $1`},
	// The retry cap's counter, not history: it means nothing once the project is gone.
	{"retry_attempts", `DELETE FROM retry_attempts WHERE project_id = $1`},
	// A backfill can be resumed, so a job left behind could run its statement against a later project with this id.
	{"backfill_jobs", `DELETE FROM backfill_jobs WHERE project_id = $1`},
	// Revoked API keys are kept for the life of the project (EXC-1292), no longer.
	{"revoked_api_keys", `DELETE FROM revoked_api_keys WHERE project_id = $1`},
	// Ended app sign-ins: the project's tokens go with it (EXC-1325).
	{"ended_sessions", `DELETE FROM ended_sessions WHERE project_id = $1`},
}

// projectOwnedTable pairs a table with its constant delete statement.
type projectOwnedTable struct {
	name      string
	deleteSQL string
}

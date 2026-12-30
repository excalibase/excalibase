package postgres

import "testing"

// The plan counts 36 database-level tables and 27 container-level ones. Five of the
// database-level ones (column_policies, legacy_permissions_migrated,
// project_exposure_settings, rls_policies, table_grants) were dropped in migrations 000034
// and 000066, three maintenance tables (000137) were added, and host_log_cursors and
// host_log_budget are database-level too: the host log shipper only ships database
// containers. mcp_confirmations (EXC-914) is an owner table, due_work (EXC-424), retry_attempts (EXC-762) and backfill_jobs (EXC-935) are database-level, database_endpoint_bans (EXC-923) and database_ipv6_addresses (EXC-925) are database-level, project_ssh_tunnel (EXC-966) and function_turns (EXC-31) are database-level, project_audit is an owner table, app_surge_windows (EXC-918) is an owner table: billed time outlives the app, and ssh_tunnel_sessions (EXC-966) is an owner table: tunnel history outlives the project. member_grants and sdk_keys_made (EXC-988) are owner tables: who gave or made what outlives the project. serverless_waker_routes (EXC-995) is database-level. So there are 45 database-level, 26 container-level and 13 owner tables, 85 in all. app_secret_reap_marks (EXC-1105) is an owner table: the row goes with its app by its own foreign key. pending_session_ends (bug 58) is database-level. serverless_state_log (EXC-996) is an owner table: billed compute outlives the project. revoked_api_keys (EXC-1221) is an owner table: a revoked key stays refused after the project is gone. confirm_mail_sends is an owner table: the organisation's daily mail count outlives the project. ended_sessions (EXC-1325) is database-level: app users are signed in per database.
func TestProjectIdTableScopesMatchThePlan(t *testing.T) {
	counts := map[ProjectIDScope]int{}
	for _, scope := range ProjectIDTables {
		counts[scope]++
	}
	want := map[ProjectIDScope]int{ScopeDatabase: 46, ScopeContainer: 26, ScopeOwner: 15, ScopeCredential: 1}
	for scope, n := range want {
		if counts[scope] != n {
			t.Errorf("%s tables: got %d, want %d", scope, counts[scope], n)
		}
	}
	if len(ProjectIDTables) != 88 {
		t.Errorf("got %d classified tables, want 88", len(ProjectIDTables))
	}
}

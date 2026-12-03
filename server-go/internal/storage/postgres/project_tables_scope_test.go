package postgres

import "testing"

// The plan counts 36 database-level tables and 27 container-level ones. Five of the
// database-level ones (column_policies, legacy_permissions_migrated,
// project_exposure_settings, rls_policies, table_grants) were dropped in migrations 000034
// and 000066, three maintenance tables (000137) were added, and host_log_cursors and
// host_log_budget are database-level too: the host log shipper only ships database
// containers. mcp_confirmations (EXC-914) is an owner table, due_work (EXC-424) and retry_attempts (EXC-762) are database-level, and project_audit is an owner table. So there are 38 database-level, 25 container-level and 7 owner tables, 71 in all.
func TestProjectIdTableScopesMatchThePlan(t *testing.T) {
	counts := map[ProjectIDScope]int{}
	for _, scope := range ProjectIDTables {
		counts[scope]++
	}
	want := map[ProjectIDScope]int{ScopeDatabase: 38, ScopeContainer: 25, ScopeOwner: 7, ScopeCredential: 1}
	for scope, n := range want {
		if counts[scope] != n {
			t.Errorf("%s tables: got %d, want %d", scope, counts[scope], n)
		}
	}
	if len(ProjectIDTables) != 71 {
		t.Errorf("got %d classified tables, want 71", len(ProjectIDTables))
	}
}

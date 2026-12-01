package postgres

import "testing"

// The plan counts 36 database-level tables; five of them (column_policies,
// legacy_permissions_migrated, project_exposure_settings, rls_policies,
// table_grants) were dropped in migrations 000034 and 000066, and three
// maintenance tables (000137) were added, so main has 34, which makes 67 tables
// with project_id, not 69.
func TestProjectIdTableScopesMatchThePlan(t *testing.T) {
	counts := map[ProjectIDScope]int{}
	for _, scope := range ProjectIDTables {
		counts[scope]++
	}
	want := map[ProjectIDScope]int{ScopeDatabase: 34, ScopeContainer: 27, ScopeOwner: 5, ScopeCredential: 1}
	for scope, n := range want {
		if counts[scope] != n {
			t.Errorf("%s tables: got %d, want %d", scope, counts[scope], n)
		}
	}
	if len(ProjectIDTables) != 67 {
		t.Errorf("got %d classified tables, want 67", len(ProjectIDTables))
	}
}

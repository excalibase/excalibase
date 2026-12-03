package postgres

import "testing"

func TestContainerTablesAreThe25ContainerLevelOnes(t *testing.T) {
	tables := ContainerTables()
	if len(tables) != 25 {
		t.Fatalf("25 container-level tables, got %d", len(tables))
	}
	// The host log shipper only ships database containers (hostlogs/shipper.go), so its
	// cursor and budget tables are per database; host_log_cursors.container_id is the Docker id.
	for _, table := range []string{"host_log_cursors", "host_log_budget"} {
		if ProjectIDTables[table] != ScopeDatabase {
			t.Errorf("%s ships database containers only: it is database-level", table)
		}
	}
}

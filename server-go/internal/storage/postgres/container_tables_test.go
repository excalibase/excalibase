//go:build integration

package postgres

import "testing"

const (
	containerTablesMigration = 140
	containerTablesPrior     = 139
)

func columnExists(t *testing.T, store *Store, table, column string) bool {
	t.Helper()
	return syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2`, table, column) == 1
}

// A table that already has a container_id of its own (host_log_cursors had: the Docker
// container) must be found before a migration silently skips its ADD COLUMN IF NOT EXISTS.
func TestNoContainerTableHasItsTargetColumnBeforeTheMigration(t *testing.T) {
	ownServer(t)
	store := strictStore(t)
	if err := store.migrateTo(containerTablesPrior); err != nil {
		t.Fatal(err)
	}
	for _, table := range ContainerTables() {
		if columnExists(t, store, table, "container_id") {
			t.Errorf("%s already has a container_id column of its own: classify it apart from the container-level tables", table)
		}
	}
	if columnExists(t, store, "sites", "cors_database_id") {
		t.Error("sites.cors_database_id already exists")
	}
}

func TestContainerTablesHaveTheirColumn(t *testing.T) {
	store := strictStore(t)
	for _, table := range ConstrainedContainerTables() {
		if syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE table_name = $1 AND column_name = 'container_id' AND data_type = 'text' AND is_nullable = 'NO'`, table) != 1 {
			t.Errorf("%s.container_id must exist, NOT NULL text", table)
		}
	}
	if syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'sites' AND column_name = 'cors_database_id' AND is_nullable = 'YES'`) != 1 {
		t.Error("sites.cors_database_id must exist, nullable")
	}
}

func TestOwnerTablesHaveNoContainerColumn(t *testing.T) {
	store := strictStore(t)
	for table, scope := range ProjectIDTables {
		if scope == ScopeContainer || table == "database_instances" || table == "host_log_cursors" {
			continue
		}
		if columnExists(t, store, table, "container_id") {
			t.Errorf("%s is not container-level and must not carry a container column", table)
		}
	}
}

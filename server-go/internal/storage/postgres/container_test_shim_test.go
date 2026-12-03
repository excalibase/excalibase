//go:build integration

package postgres

import (
	"database/sql"
	"testing"
)

// Most tests seed rows with raw SQL that knows nothing of containers (they predate them). A default on
// each container_id gives such a row a container of its own, so those seeds keep working. A test that is
// about containers, or about how the code writes them, takes strictStore: no default, as in production.

// strictStore is testStore with no container default: a write that forgets its container fails, as it does in production.
func strictStore(t *testing.T) *Store {
	t.Helper()
	store := testStore(t)
	if err := store.DropContainerDefaultsForTests(); err != nil {
		t.Fatal(err)
	}
	return store
}

// seed is the connection for statements that seed rows; the container default applies to it only.
func (s *Store) seed() *sql.DB {
	pool, err := s.SeedDB()
	if err != nil {
		panic(err)
	}
	return pool
}

// seedDatabaseRow makes sure the project has a database row (and so a container), as every real project does. The code under
// test names the container through that row and refuses a project that has none.
func seedDatabaseRow(t *testing.T, store *Store, projectID string) {
	t.Helper()
	if _, err := store.seed().Exec(`INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at)
		VALUES ($1, 'org-seed', 'u-seed', 'ACTIVE', $1, 'ns-'||$1, '1Gi', FALSE, NOW()) ON CONFLICT (project_id) DO NOTHING`, projectID); err != nil {
		t.Fatalf("seed database row %s: %v", projectID, err)
	}
}

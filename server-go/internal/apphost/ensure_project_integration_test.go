//go:build integration

package apphost_test

import "testing"

// ensureProjects gives each project the database row (and so the container) that every real project has. The code under test names a
// container through that row and refuses a project without one.
func ensureProjects(t *testing.T, projects ...string) {
	t.Helper()
	newPGAppStore(t)
	pool, err := sharedStore.SeedDB()
	if err != nil {
		t.Fatalf("seed pool: %v", err)
	}
	for _, project := range projects {
		if _, err := pool.Exec(`INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at)
			VALUES ($1, 'org-seed', 'u-seed', 'ACTIVE', $1, 'ns-'||$1, '1Gi', FALSE, NOW()) ON CONFLICT (project_id) DO NOTHING`, project); err != nil {
			t.Fatalf("seed database row %s: %v", project, err)
		}
	}
}

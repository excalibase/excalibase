//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"testing"
)

// EXC-940 (plan EXC-764, R1): the mirror triggers keep a container for every
// database the previous binary writes. These tests write the way that binary
// does: plain SQL that knows nothing of container_id.

const (
	containerMigration = 139
	priorMigration     = 138
	containerIDPattern = `^prj-[a-z2-7]{12}$`
)

type projectContainer struct {
	ID, OrgID, OwnerID, Name, Namespace, Status string
	LegacyID                                    sql.NullString
	DeletedAt                                   sql.NullTime
}

func oldBinaryInsert(t *testing.T, store *Store, id, org string) {
	t.Helper()
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at)
		VALUES ($1, $2, 'u-1', 'ACTIVE', 'Name '||$1, 'ns-'||$1, '1Gi', FALSE, NOW())`, id, org)
}

func syncString(t *testing.T, store *Store, query string, args ...any) string {
	t.Helper()
	var value sql.NullString
	if err := store.db.QueryRowContext(context.Background(), query, args...).Scan(&value); err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("%s: %v", query, err)
	}
	return value.String
}

func syncInt(t *testing.T, store *Store, query string, args ...any) int {
	t.Helper()
	var value int
	if err := store.db.QueryRowContext(context.Background(), query, args...).Scan(&value); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return value
}

func containerIDOf(t *testing.T, store *Store, projectID string) string {
	t.Helper()
	return syncString(t, store, `SELECT container_id FROM database_instances WHERE project_id = $1`, projectID)
}

func containerByID(t *testing.T, store *Store, id string) projectContainer {
	t.Helper()
	var row projectContainer
	err := store.db.QueryRowContext(context.Background(),
		`SELECT id, org_id, owner_id, name, namespace, status, legacy_id, deleted_at FROM projects WHERE id = $1`, id).
		Scan(&row.ID, &row.OrgID, &row.OwnerID, &row.Name, &row.Namespace, &row.Status, &row.LegacyID, &row.DeletedAt)
	if err != nil {
		t.Fatalf("container %s: %v", id, err)
	}
	return row
}

func syncErrors(t *testing.T, store *Store, trigger string) int {
	t.Helper()
	return syncInt(t, store, `SELECT count(*) FROM container_sync_errors WHERE trigger_name = $1`, trigger)
}

func TestMigrationAddsProjectsAndContainerIds(t *testing.T) {
	store := strictStore(t)
	for _, table := range []string{"projects", "container_sync_errors"} {
		if syncInt(t, store, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1`, table) != 1 {
			t.Errorf("table %s is missing", table)
		}
	}
	if syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'database_instances' AND column_name = 'container_id' AND is_nullable = 'NO'`) != 1 {
		t.Error("database_instances.container_id must exist and be NOT NULL")
	}
	oldInsert(t, store, "proj-aaa", "org-1")
	id := containerIDOf(t, store, "proj-aaa")
	if !regexp.MustCompile(containerIDPattern).MatchString(id) {
		t.Fatalf("container id %q must be prj- and 12 lowercase base32 characters (DNS safe)", id)
	}
	if _, err := store.seed().Exec(`INSERT INTO projects (id, org_id) VALUES ('PRJ-UPPER', 'o')`); err == nil {
		t.Error("projects must refuse an id that is not DNS safe")
	}
}

func TestMigrationRefusesDatabaseIdStartingWithPrj(t *testing.T) {
	ownServer(t)
	store := strictStore(t)
	if err := store.migrateTo(priorMigration); err != nil {
		t.Fatal(err)
	}
	oldBinaryInsert(t, store, "prj-clash1", "org-1")
	oldBinaryInsert(t, store, "proj-fine", "org-1")

	err := store.migrateTo(containerMigration)
	if err == nil || !strings.Contains(err.Error(), "prj-clash1") {
		t.Fatalf("R1 must refuse and name the id, got %v", err)
	}
	if strings.Contains(err.Error(), "proj-fine") {
		t.Errorf("only the clashing ids are named: %v", err)
	}
	// One transaction: a refused migration leaves nothing behind. The runbook
	// forces the version back, so do the same here.
	if syncInt(t, store, `SELECT count(*) FROM information_schema.tables WHERE table_name = 'projects'`) != 0 {
		t.Error("a refused R1 left the projects table behind")
	}
	if syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'database_instances' AND column_name = 'container_id'`) != 0 {
		t.Error("a refused R1 left container_id behind")
	}
	forceVersion(t, store, priorMigration)
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'prj-clash1'`)
	if err := store.migrateTo(containerMigration); err != nil {
		t.Fatalf("after the runbook steps the migration must run: %v", err)
	}
}

func forceVersion(t *testing.T, store *Store, version int) {
	t.Helper()
	m, err := newMigrator(store.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = m.Close() }()
	if err := m.Force(version); err != nil {
		t.Fatal(err)
	}
}

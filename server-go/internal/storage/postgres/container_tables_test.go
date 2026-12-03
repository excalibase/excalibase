//go:build integration

package postgres

import (
	"context"
	"testing"
)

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
	store := testStore(t)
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

func TestContainerTablesGainTheirColumnAndTrigger(t *testing.T) {
	store := testStore(t)
	for _, table := range append(ContainerTables(), LaterContainerTables()...) {
		column := "container_id"
		if syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE table_name = $1 AND column_name = $2 AND data_type = 'text' AND is_nullable = 'YES'`, table, column) != 1 {
			t.Errorf("%s.%s must exist, nullable text", table, column)
		}
		if syncInt(t, store, `SELECT count(*) FROM pg_trigger WHERE tgrelid = $1::regclass AND tgname = 't4_container_id' AND NOT tgisinternal`, table) != 1 {
			t.Errorf("%s has no T4 trigger", table)
		}
	}
	if syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'sites' AND column_name = 'cors_database_id' AND is_nullable = 'YES'`) != 1 {
		t.Error("sites.cors_database_id must exist, nullable")
	}
}

func TestOwnerTablesHaveNoContainerColumnOrTrigger(t *testing.T) {
	store := testStore(t)
	for table, scope := range ProjectIDTables {
		if scope == ScopeContainer || table == "database_instances" || table == "host_log_cursors" {
			continue
		}
		if columnExists(t, store, table, "container_id") {
			t.Errorf("%s is not container-level and must not carry a container column", table)
		}
		if syncInt(t, store, `SELECT count(*) FROM pg_trigger WHERE tgrelid = $1::regclass AND tgname = 't4_container_id'`, table) != 0 {
			t.Errorf("%s must have no T4 trigger", table)
		}
	}
}

func TestOwnerTablesWithEmptyProjectIdRaiseNoSyncError(t *testing.T) {
	store := testStore(t)
	mustExec(t, store, `INSERT INTO abuse_review (owner_id, project_id, signal, first_seen, last_seen, peak, evidence)
		VALUES ('u-1', '', 'sig', NOW(), NOW(), 1, '{}')`)
	if got := syncInt(t, store, `SELECT count(*) FROM container_sync_errors`); got != 0 {
		t.Errorf("an owner-level row with no project raised %d sync errors", got)
	}
}

func TestContainerTableInsertFillsContainerId(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-t4", "org-1")
	container := containerIDOf(t, store, "proj-t4")

	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-t4', 'a1', 'app', 'RUNNING', '{}')`)
	mustExec(t, store, `INSERT INTO sites (id, project_id, name, hostname, created_by) VALUES ('s1', 'proj-t4', 'site', 'h.t4.test', 'u-1')`)

	for _, query := range []string{
		`SELECT container_id FROM apps WHERE id = 'a1'`,
		`SELECT container_id FROM sites WHERE id = 's1'`,
	} {
		if got := syncString(t, store, query); got != container {
			t.Errorf("%s = %q, want %q", query, got, container)
		}
	}
}

func TestT4LeavesASuppliedIdAloneAndStandsAsideForV2(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-sup", "org-1")
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc, container_id) VALUES ('proj-sup', 'a1', 'app', 'RUNNING', '{}', 'prj-cccccccccccc')`)
	if got := syncString(t, store, `SELECT container_id FROM apps WHERE id = 'a1'`); got != "prj-cccccccccccc" {
		t.Errorf("a supplied container id was replaced by %q", got)
	}
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range []string{`SET LOCAL excalibase.writer = 'v2'`,
		`INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-sup', 'a2', 'app2', 'RUNNING', '{}')`} {
		if _, err := tx.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	var got *string
	if err := tx.QueryRow(`SELECT container_id FROM apps WHERE id = 'a2'`).Scan(&got); err != nil || got != nil {
		t.Errorf("under v2 the trigger stands aside: %v %v", got, err)
	}
}

func TestT4MissLeavesNullAndRecordsAnError(t *testing.T) {
	store := testStore(t)
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-nobody', 'a1', 'app', 'RUNNING', '{}')`)
	if got := syncString(t, store, `SELECT container_id FROM apps WHERE id = 'a1'`); got != "" {
		t.Errorf("T4 never mints: container_id = %q", got)
	}
	if syncInt(t, store, `SELECT count(*) FROM container_sync_errors WHERE trigger_name = 'T4' AND table_name = 'apps' AND key = 'proj-nobody'`) != 1 {
		t.Error("a miss is recorded, not swallowed")
	}
}

func TestT4NeverFailsTheInsert(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-lock", "org-1")
	holder, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.Exec(`LOCK TABLE database_instances IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	writer, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback() }()
	if _, err := writer.Exec(`SET LOCAL lock_timeout = '200ms'`); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(`INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-lock', 'a1', 'app', 'RUNNING', '{}')`); err != nil {
		t.Fatalf("the lookup failed and took the old binary's insert with it: %v", err)
	}
	var state string
	if err := writer.QueryRow(`SELECT sqlstate FROM container_sync_errors WHERE trigger_name = 'T4'`).Scan(&state); err != nil || state != "55P03" {
		t.Errorf("the failure is recorded with its sqlstate: %q %v", state, err)
	}
}

func TestContainerTablesBackfillExistingRowsAndIsIdempotent(t *testing.T) {
	store := testStore(t)
	if err := store.migrateTo(containerTablesPrior); err != nil {
		t.Fatal(err)
	}
	oldInsert(t, store, "proj-bf", "org-1")
	container := containerIDOf(t, store, "proj-bf")
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-bf', 'a1', 'app', 'RUNNING', '{}'), ('proj-orphan', 'a2', 'app', 'RUNNING', '{}')`)
	if err := store.migrateTo(containerTablesMigration); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		if got := syncString(t, store, `SELECT container_id FROM apps WHERE id = 'a1'`); got != container {
			t.Errorf("%s: backfilled app container %q, want %q", when, got, container)
		}
		if got := syncString(t, store, `SELECT container_id FROM apps WHERE id = 'a2'`); got != "" {
			t.Errorf("%s: a row of no project stays NULL, got %q", when, got)
		}
	}
	check("after the migration")
	body, err := migrationsFS.ReadFile("migrations/000140_container_tables.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if _, err := store.db.Exec(string(body)); err != nil {
			t.Fatalf("running it again (%d) must be safe: %v", run, err)
		}
		check("after a repeat")
	}
}

func TestDeleteTriggerKeepsContainerWhenAnAppCarriesOnlyTheContainerId(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-own", "org-1")
	container := containerIDOf(t, store, "proj-own")
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc, container_id) VALUES ('db-other', 'a1', 'app', 'RUNNING', '{}', $1)`, container)

	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-own'`)
	if got := containerByID(t, store, container).Status; got != "DELETED" {
		t.Errorf("an app that names the container keeps it, marked DELETED; status %s", got)
	}
}

func TestDeleteTriggerKeepsContainerWhenASiteCarriesOnlyTheContainerId(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-own2", "org-1")
	container := containerIDOf(t, store, "proj-own2")
	mustExec(t, store, `INSERT INTO sites (id, project_id, name, hostname, created_by, container_id) VALUES ('s10', 'db-x', 'site2', 'h.own2.test', 'u-1', $1)`, container)

	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-own2'`)
	if got := containerByID(t, store, container).Status; got != "DELETED" {
		t.Errorf("a site that names the container keeps it too; status %s", got)
	}
}

func TestContainerTableGapsAreCountedByParity(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-gap", "org-1")
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`SET LOCAL excalibase.writer = 'v2'`,
		`INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-gap', 'a1', 'app', 'RUNNING', '{}')`} {
		if _, err := tx.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-of-nobody', 'a2', 'app', 'RUNNING', '{}')`)
	mustExec(t, store, `UPDATE container_sync_errors SET resolved_at = NOW()`)

	got, err := store.ContainerParity(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.ContainerTableGaps != 1 || got.Clean() {
		t.Errorf("one row of a live project has no container (the row of no project is a leftover, not a gap): %+v", got)
	}
}

// The old binary's insert must not pay for T4 in memory or fail because of it: site_deploy_code
// holds a packed bytea of up to ~64 MiB.
func TestT4DoesNotFailAnOldInsertOfALargeRow(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-big", "org-1")
	mustExec(t, store, `INSERT INTO sites (id, project_id, name, hostname, created_by) VALUES ('s-big', 'proj-big', 'big', 'big.test', 'u-1')`)
	mustExec(t, store, `INSERT INTO site_deploys (id, site_id, project_id, status, manifest, file_count, total_bytes, spa_fallback, created_by)
		VALUES ('d-big', 's-big', 'proj-big', 'SUCCEEDED', '{}', 1, 1, TRUE, 'u-1')`)

	mustExec(t, store, `INSERT INTO site_deploy_code (deploy_id, site_id, project_id, packed) VALUES ('d-big', 's-big', 'proj-big', convert_to(repeat('x', 16 * 1024 * 1024), 'UTF8'))`)

	if got := syncString(t, store, `SELECT container_id FROM site_deploy_code`); got != containerIDOf(t, store, "proj-big") {
		t.Errorf("container_id = %q", got)
	}
	if syncInt(t, store, `SELECT count(*) FROM container_sync_errors`) != 0 {
		t.Error("a large row raised a sync error")
	}
}

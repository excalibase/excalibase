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

func oldInsert(t *testing.T, store *Store, id, org string) {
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
	store := testStore(t)
	for _, table := range []string{"projects", "container_sync_errors"} {
		if syncInt(t, store, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1`, table) != 1 {
			t.Errorf("table %s is missing", table)
		}
	}
	if syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'database_instances' AND column_name = 'container_id' AND is_nullable = 'YES'`) != 1 {
		t.Error("database_instances.container_id must exist and be nullable")
	}
	oldInsert(t, store, "proj-aaa", "org-1")
	id := containerIDOf(t, store, "proj-aaa")
	if !regexp.MustCompile(containerIDPattern).MatchString(id) {
		t.Fatalf("container id %q must be prj- and 12 lowercase base32 characters (DNS safe)", id)
	}
	if _, err := store.db.Exec(`INSERT INTO projects (id, org_id) VALUES ('PRJ-UPPER', 'o')`); err == nil {
		t.Error("projects must refuse an id that is not DNS safe")
	}
}

func TestMigrationRefusesDatabaseIdStartingWithPrj(t *testing.T) {
	store := testStore(t)
	if err := store.migrateTo(priorMigration); err != nil {
		t.Fatal(err)
	}
	oldInsert(t, store, "prj-clash1", "org-1")
	oldInsert(t, store, "proj-fine", "org-1")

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

func TestOldBinaryInsertGetsOneContainer(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-one", "org-1")

	id := containerIDOf(t, store, "proj-one")
	if id == "" {
		t.Fatal("an insert by the previous binary got no container")
	}
	if got := syncInt(t, store, `SELECT count(*) FROM projects`); got != 1 {
		t.Fatalf("want exactly one container, got %d", got)
	}
	row := containerByID(t, store, id)
	if row.OrgID != "org-1" || row.OwnerID != "u-1" || row.Name != "Name proj-one" || row.Namespace != "ns-proj-one" || row.Status != "ACTIVE" {
		t.Errorf("container does not mirror the database row: %+v", row)
	}
	if row.LegacyID.String != "proj-one" {
		t.Errorf("a minted container carries the old id as legacy_id, got %+v", row.LegacyID)
	}
}

func TestOnlyOneFunctionMintsContainerIds(t *testing.T) {
	store := testStore(t)
	rows, err := store.db.Query(`SELECT proname FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname = 'public' AND prosrc LIKE '%''prj-''%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var minters []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		minters = append(minters, name)
	}
	if len(minters) != 1 || minters[0] != "dbi_ensure_container" {
		t.Fatalf("exactly dbi_ensure_container may mint prj- ids, found %v", minters)
	}
	for _, trigger := range []string{"dbi_t1_container_insert", "dbi_t2_container_update", "dbi_t3_container_delete"} {
		if syncInt(t, store, `SELECT count(*) FROM pg_trigger WHERE tgname = $1 AND NOT tgisinternal`, trigger) != 1 {
			t.Errorf("trigger %s is missing", trigger)
		}
	}
}

func TestNoDatabaseFlipKeepsContainer(t *testing.T) {
	store := testStore(t)
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at)
		VALUES ('proj-stub', 'org-1', 'u-1', 'ACTIVE', 'Stub', 'ns-stub', '1Gi', TRUE, NOW())`)
	before := containerIDOf(t, store, "proj-stub")
	if before == "" {
		t.Fatal("a project without a database still gets its container")
	}
	snapshot := containerByID(t, store, before)

	mustExec(t, store, `UPDATE database_instances SET no_database = FALSE WHERE project_id = 'proj-stub'`)

	if after := containerIDOf(t, store, "proj-stub"); after != before {
		t.Fatalf("the flip changed the container from %s to %s", before, after)
	}
	if got := syncInt(t, store, `SELECT count(*) FROM projects`); got != 1 {
		t.Fatalf("the flip minted another container: %d", got)
	}
	if after := containerByID(t, store, before); after != snapshot {
		t.Errorf("the flip changed the container: %+v -> %+v", snapshot, after)
	}
}

func TestUpdateCopiesChangedColumnsAndMapsStatus(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-up", "org-1")
	id := containerIDOf(t, store, "proj-up")

	mustExec(t, store, `UPDATE database_instances SET project_name = 'Renamed', org_id = 'org-2', owner_id = 'u-2' WHERE project_id = 'proj-up'`)
	row := containerByID(t, store, id)
	if row.Name != "Renamed" || row.OrgID != "org-2" || row.OwnerID != "u-2" {
		t.Errorf("changed columns are not copied: %+v", row)
	}
	for status, want := range map[string]string{"PAUSED": "ACTIVE", "FAILED": "ACTIVE", "PENDING_DELETION": "PENDING_DELETION", "DELETING": "DELETING", "BACKUPS_PENDING_DELETE": "BACKUPS_PENDING_DELETE"} {
		mustExec(t, store, `UPDATE database_instances SET status = $2 WHERE project_id = $1`, "proj-up", status)
		if got := containerByID(t, store, id).Status; got != want {
			t.Errorf("status %s maps to %s, got %s", status, want, got)
		}
	}
	mustExec(t, store, `UPDATE database_instances SET deletion_scheduled_at = NOW(), deletion_due_at = NOW() + interval '1 day' WHERE project_id = 'proj-up'`)
	if syncInt(t, store, `SELECT count(*) FROM projects WHERE deletion_scheduled_at IS NOT NULL AND deletion_due_at IS NOT NULL`) != 1 {
		t.Error("the deletion grace columns are not copied")
	}
}

func TestUpdateOfASecondDatabaseDoesNotTouchTheContainer(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-first", "org-1")
	id := containerIDOf(t, store, "proj-first")
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, container_id)
		VALUES ('db-second', 'org-1', 'u-1', 'ACTIVE', 'Second', 'ns-second', '1Gi', FALSE, $1)`, id)

	mustExec(t, store, `UPDATE database_instances SET project_name = 'Changed' WHERE project_id = 'proj-first'`)

	if got := containerByID(t, store, id).Name; got != "Name proj-first" {
		t.Errorf("a container holding two databases is not mirrored from one of them, name = %q", got)
	}
}

func TestUpdateNeverOverwritesADeletedContainer(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-gone", "org-1")
	id := containerIDOf(t, store, "proj-gone")
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-gone', 'a1', 'app', 'RUNNING', '{}')`)
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-gone'`)
	if containerByID(t, store, id).Status != "DELETED" {
		t.Fatal("setup: the container should be marked DELETED")
	}
	oldInsert(t, store, "other", "org-1")
	mustExec(t, store, `UPDATE database_instances SET container_id = $1 WHERE project_id = 'other'`, id)
	mustExec(t, store, `UPDATE database_instances SET status = 'DELETING' WHERE project_id = 'other'`)
	if got := containerByID(t, store, id).Status; got != "DELETED" {
		t.Errorf("a database update overwrote a DELETED container with %s", got)
	}
}

func TestSyncTriggerNeverFailsOldBinaryWrite(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-before", "org-1")
	mustExec(t, store, `CREATE FUNCTION test_block_projects() RETURNS trigger AS $$
		BEGIN RAISE EXCEPTION 'blocked by test' USING ERRCODE = '23514'; END $$ LANGUAGE plpgsql`)
	mustExec(t, store, `CREATE TRIGGER test_block BEFORE INSERT OR UPDATE OR DELETE ON projects
		FOR EACH ROW EXECUTE FUNCTION test_block_projects()`)

	oldInsert(t, store, "proj-blocked", "org-1")
	if containerIDOf(t, store, "proj-blocked") != "" {
		t.Error("the insert should have been left without a container")
	}
	mustExec(t, store, `UPDATE database_instances SET org_id = 'org-9', project_name = 'N' WHERE project_id = 'proj-before'`)
	if got := syncString(t, store, `SELECT org_id FROM database_instances WHERE project_id = 'proj-before'`); got != "org-9" {
		t.Errorf("the old binary's update was lost: org = %q", got)
	}
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-before'`)
	if syncInt(t, store, `SELECT count(*) FROM database_instances WHERE project_id = 'proj-before'`) != 0 {
		t.Error("the old binary's delete was refused")
	}
	for _, trigger := range []string{"T1", "T2", "T3"} {
		if syncErrors(t, store, trigger) == 0 {
			t.Errorf("%s failed silently: no container_sync_errors row", trigger)
		}
	}
}

func TestSyncTriggerSurvivesAnUnwritableErrorTable(t *testing.T) {
	store := testStore(t)
	mustExec(t, store, `CREATE FUNCTION test_block_projects() RETURNS trigger AS $$
		BEGIN RAISE EXCEPTION 'blocked by test'; END $$ LANGUAGE plpgsql`)
	mustExec(t, store, `CREATE TRIGGER test_block BEFORE INSERT ON projects FOR EACH ROW EXECUTE FUNCTION test_block_projects()`)
	mustExec(t, store, `ALTER TABLE container_sync_errors RENAME TO container_sync_errors_away`)

	oldInsert(t, store, "proj-still-written", "org-1")

	if syncInt(t, store, `SELECT count(*) FROM database_instances WHERE project_id = 'proj-still-written'`) != 1 {
		t.Fatal("a broken error table failed the old binary's write")
	}
}

func TestSyncErrorIsRecordedNotSwallowed(t *testing.T) {
	store := testStore(t)
	mustExec(t, store, `CREATE FUNCTION test_block_projects() RETURNS trigger AS $$
		BEGIN RAISE EXCEPTION 'blocked by test' USING ERRCODE = '23514'; END $$ LANGUAGE plpgsql`)
	mustExec(t, store, `CREATE TRIGGER test_block BEFORE INSERT ON projects FOR EACH ROW EXECUTE FUNCTION test_block_projects()`)

	oldInsert(t, store, "proj-recorded", "org-1")

	var trigger, table, key, state, message string
	err := store.db.QueryRow(`SELECT trigger_name, table_name, key, sqlstate, message FROM container_sync_errors`).Scan(&trigger, &table, &key, &state, &message)
	if err != nil {
		t.Fatalf("no error row recorded: %v", err)
	}
	if trigger != "T1" || table != "database_instances" || key != "proj-recorded" || state != "23514" || !strings.Contains(message, "blocked by test") {
		t.Errorf("the row must say what failed: %s %s %s %s %q", trigger, table, key, state, message)
	}
}

func TestV2WriterSkipsTheMirrorTriggers(t *testing.T) {
	store := testStore(t)
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range []string{
		`SET LOCAL excalibase.writer = 'v2'`,
		`INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database)
			VALUES ('db-v2', 'org-1', 'u-1', 'ACTIVE', 'V2', 'ns-v2', '1Gi', FALSE)`,
		`UPDATE database_instances SET org_id = 'org-2' WHERE project_id = 'db-v2'`,
	} {
		if _, err := tx.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var containers, withID int
	if err := tx.QueryRow(`SELECT (SELECT count(*) FROM projects), (SELECT count(*) FROM database_instances WHERE container_id IS NOT NULL)`).Scan(&containers, &withID); err != nil {
		t.Fatal(err)
	}
	if containers != 0 || withID != 0 {
		t.Fatalf("the v2 writer owns its container writes, triggers must skip: containers=%d withID=%d", containers, withID)
	}
	if _, err := tx.Exec(`DELETE FROM database_instances WHERE project_id = 'db-v2'`); err != nil {
		t.Fatal(err)
	}
}

func TestCallerSuppliedContainerIdIsKept(t *testing.T) {
	store := testStore(t)
	mustExec(t, store, `INSERT INTO projects (id, org_id) VALUES ('prj-aaaaaaaaaaaa', 'org-1')`)
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, container_id)
		VALUES ('db-x', 'org-1', 'u-1', 'ACTIVE', 'X', 'ns-x', '1Gi', FALSE, 'prj-aaaaaaaaaaaa')`)
	if containerIDOf(t, store, "db-x") != "prj-aaaaaaaaaaaa" || syncInt(t, store, `SELECT count(*) FROM projects`) != 1 {
		t.Fatal("T1 must leave a caller-supplied container alone and mint nothing")
	}
}

func TestDeleteTriggerHardDeletesAnEmptyContainer(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-empty", "org-1")
	oldInsert(t, store, "proj-kept", "org-1")

	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-empty'`)

	if got := syncInt(t, store, `SELECT count(*) FROM projects`); got != 1 {
		t.Fatalf("the deleted project's container should be gone, %d containers remain", got)
	}
	if syncInt(t, store, `SELECT count(*) FROM projects WHERE legacy_id = 'proj-empty'`) != 0 {
		t.Error("the container of the deleted project is still there")
	}
}

func TestDeleteTriggerKeepsContainerWithAppsOrSites(t *testing.T) {
	cases := map[string]string{
		"app":  `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-has', 'a1', 'app', 'RUNNING', '{}')`,
		"site": `INSERT INTO sites (id, project_id, name, hostname, created_by) VALUES ('s1', 'proj-has', 'site', 'h.example.test', 'u-1')`,
	}
	for kind, seed := range cases {
		t.Run(kind, func(t *testing.T) {
			store := testStore(t)
			oldInsert(t, store, "proj-has", "org-1")
			id := containerIDOf(t, store, "proj-has")
			mustExec(t, store, seed)
			mustExec(t, store, `UPDATE database_instances SET status = 'DELETING' WHERE project_id = 'proj-has'`)

			mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-has'`)

			row := containerByID(t, store, id)
			if row.Status != "DELETED" || !row.DeletedAt.Valid {
				t.Errorf("the container must be marked DELETED with deleted_at, got %+v", row)
			}
			if syncInt(t, store, `SELECT count(*) FROM container_sync_errors WHERE trigger_name = 'T3' AND key = 'proj-has' AND level = 'info'`) != 1 {
				t.Error("marking a container leaves an info row for the runbook and the parity check")
			}
		})
	}
}

func TestDeleteTriggerKeepsContainerWhileAnotherDatabaseRemains(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-a", "org-1")
	id := containerIDOf(t, store, "proj-a")
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, container_id)
		VALUES ('db-b', 'org-1', 'u-1', 'ACTIVE', 'B', 'ns-b', '1Gi', FALSE, $1)`, id)

	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-a'`)

	if got := containerByID(t, store, id).Status; got == "DELETED" {
		t.Error("a container that still holds a database must not be marked deleted")
	}
}

func TestReinsertAfterMarkedDeleteReusesContainer(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-again", "org-1")
	id := containerIDOf(t, store, "proj-again")
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-again', 'a1', 'app', 'RUNNING', '{}')`)
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-again'`)

	oldInsert(t, store, "proj-again", "org-1")

	if got := containerIDOf(t, store, "proj-again"); got != id {
		t.Fatalf("a retry of the same id keeps its apps' container: %s != %s", got, id)
	}
	row := containerByID(t, store, id)
	if row.Status != "ACTIVE" || row.DeletedAt.Valid {
		t.Errorf("the reuse clears the mark: %+v", row)
	}
	if syncInt(t, store, `SELECT count(*) FROM projects`) != 1 {
		t.Error("a reuse mints nothing")
	}
}

func TestReinsertOrgMismatchMintsWithoutLegacyIdCollision(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-moved", "org-1")
	first := containerIDOf(t, store, "proj-moved")
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-moved', 'a1', 'app', 'RUNNING', '{}')`)
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-moved'`)

	oldInsert(t, store, "proj-moved", "org-2")

	second := containerIDOf(t, store, "proj-moved")
	if second == "" || second == first {
		t.Fatalf("another org must not take over the container: %q vs %q", second, first)
	}
	if containerByID(t, store, second).LegacyID.Valid {
		t.Error("the unique legacy_id is taken: the new container carries none")
	}
	if syncErrors(t, store, "T1") != 1 {
		t.Error("the mismatch is recorded")
	}
}

func TestReinsertWhileALiveDatabaseHoldsTheContainerMints(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-live", "org-1")
	first := containerIDOf(t, store, "proj-live")
	mustExec(t, store, `UPDATE database_instances SET project_id = 'proj-renamed' WHERE project_id = 'proj-live'`)

	oldInsert(t, store, "proj-live", "org-1")

	second := containerIDOf(t, store, "proj-live")
	if second == first || containerByID(t, store, second).LegacyID.Valid {
		t.Errorf("a live database holds %s: mint a new container without legacy_id, got %s", first, second)
	}
}

func TestBackfillIsIdempotent(t *testing.T) {
	store := testStore(t)
	if err := store.migrateTo(priorMigration); err != nil {
		t.Fatal(err)
	}
	oldInsert(t, store, "proj-b1", "org-1")
	oldInsert(t, store, "proj-b2", "")
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database)
		VALUES ('proj-stub', 'org-1', 'u-1', 'ACTIVE', 'Stub', 'ns-stub', '1Gi', TRUE)`)
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, deletion_scheduled_at, deletion_due_at)
		VALUES ('proj-del', 'org-1', 'u-1', 'PENDING_DELETION', 'Del', 'ns-del', '1Gi', FALSE, NOW(), NOW() + interval '1 day')`)
	if err := store.migrateTo(containerMigration); err != nil {
		t.Fatal(err)
	}

	snapshot := containerSnapshot(t, store)
	if syncInt(t, store, `SELECT count(*) FROM database_instances WHERE container_id IS NULL`) != 0 || syncInt(t, store, `SELECT count(*) FROM projects`) != 4 {
		t.Fatalf("the backfill gives every row, stubs included, one container: %s", snapshot)
	}
	if got := containerByID(t, store, containerIDOf(t, store, "proj-del")); got.Status != "PENDING_DELETION" || got.LegacyID.String != "proj-del" {
		t.Errorf("backfilled container: %+v", got)
	}

	body, err := migrationsFS.ReadFile("migrations/000139_projects_containers.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if _, err := store.db.Exec(string(body)); err != nil {
			t.Fatalf("running the migration again (%d) must be safe: %v", run, err)
		}
		if again := containerSnapshot(t, store); again != snapshot {
			t.Fatalf("run %d changed the containers:\n%s\nvs\n%s", run, snapshot, again)
		}
	}
}

func containerSnapshot(t *testing.T, store *Store) string {
	t.Helper()
	return syncString(t, store, `SELECT coalesce(string_agg(d.project_id || '=' || coalesce(d.container_id, 'NULL') || '/' || coalesce(p.status, '-'), ',' ORDER BY d.project_id), '')
		FROM database_instances d LEFT JOIN projects p ON p.id = d.container_id`)
}

func TestContainerParityCountsEachKindOfDisagreement(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	for _, id := range []string{"proj-ok", "proj-drift", "proj-dangling", "proj-marked"} {
		oldInsert(t, store, id, "org-1")
	}
	clean, err := store.ContainerParity(ctx)
	if err != nil || !clean.Clean() {
		t.Fatalf("rows written by the old binary agree with their containers: %+v %v", clean, err)
	}

	mustExec(t, store, `UPDATE projects SET name = 'edited behind the back' WHERE legacy_id = 'proj-drift'`)
	mustExec(t, store, `UPDATE database_instances SET container_id = 'prj-zzzzzzzzzzzz' WHERE project_id = 'proj-dangling'`)
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-marked', 'a1', 'app', 'RUNNING', '{}')`)
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-marked'`)
	insertAsV2Writer(t, store, "db-bare")
	mustExec(t, store, `UPDATE container_sync_errors SET resolved_at = NOW() WHERE level = 'info'`)

	got, err := store.ContainerParity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Drift != 1 || got.DanglingContainerID != 1 || got.MissingContainerID != 1 || got.UnresolvedErrors != 0 {
		t.Errorf("each disagreement is counted once, resolved rows and DELETED containers are not: %+v", got)
	}
	mustExec(t, store, `INSERT INTO container_sync_errors (trigger_name, table_name, key, sqlstate, message, level) VALUES ('T2', 'database_instances', 'proj-x', '23505', 'boom', 'error')`)
	if again, _ := store.ContainerParity(ctx); again.UnresolvedErrors != 1 {
		t.Errorf("an unresolved error row is counted: %+v", again)
	}
}

// insertAsV2Writer inserts a database the way the new binary will: inside a
// transaction that says so, so the mirror triggers stand aside.
func insertAsV2Writer(t *testing.T, store *Store, id string) {
	t.Helper()
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SET LOCAL excalibase.writer = 'v2'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database)
		VALUES ($1, 'org-1', 'u-1', 'ACTIVE', 'Bare', 'ns-bare', '1Gi', FALSE)`, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestV2WriterDeleteLeavesTheContainerAlone(t *testing.T) {
	store := testStore(t)
	mustExec(t, store, `INSERT INTO projects (id, org_id) VALUES ('prj-bbbbbbbbbbbb', 'org-1')`)
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, container_id)
		VALUES ('db-v2del', 'org-1', 'u-1', 'ACTIVE', 'X', 'ns-x', '1Gi', FALSE, 'prj-bbbbbbbbbbbb')`)
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range []string{`SET LOCAL excalibase.writer = 'v2'`, `DELETE FROM database_instances WHERE project_id = 'db-v2del'`} {
		if _, err := tx.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	var status string
	var deleted sql.NullTime
	if err := tx.QueryRow(`SELECT status, deleted_at FROM projects WHERE id = 'prj-bbbbbbbbbbbb'`).Scan(&status, &deleted); err != nil {
		t.Fatalf("the v2 writer owns its container deletes, T3 must not remove it: %v", err)
	}
	if status != "ACTIVE" || deleted.Valid {
		t.Errorf("T3 touched the container under v2: %s %v", status, deleted)
	}
}

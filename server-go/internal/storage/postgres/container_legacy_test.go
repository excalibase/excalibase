//go:build integration

package postgres

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-945 (plan EXC-764 P6): the mirror triggers are gone, so the code that writes a legacy database row
// writes its container, in the same transaction. These tests write through the store.

// oldInsert makes a legacy project the way the provisioning service does.
func oldInsert(t *testing.T, store *Store, id, org string) {
	t.Helper()
	inst := instanceRow(id, org)
	inst.OwnerID, inst.ProjectName, inst.Namespace = "u-1", "Name "+id, "ns-"+id
	if err := store.Create(inst); err != nil {
		t.Fatalf("create %s: %v", id, err)
	}
}

func legacyUpdate(t *testing.T, store *Store, id string, change func(*domain.DatabaseInstance)) {
	t.Helper()
	inst, err := store.FindByProjectID(id)
	if err != nil {
		t.Fatal(err)
	}
	change(inst)
	if err := store.Update(inst); err != nil {
		t.Fatalf("update %s: %v", id, err)
	}
}

func addContainerApp(t *testing.T, store *Store, project, id string) {
	t.Helper()
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc, container_id) VALUES ($1, $2, 'app', 'RUNNING', '{}', (SELECT container_id FROM database_instances WHERE project_id = $1))`, project, id)
}

func TestCreateMakesOneContainerThatMirrorsTheRow(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-one", "org-1")
	id := containerIDOf(t, store, "proj-one")
	if syncInt(t, store, `SELECT count(*) FROM projects`) != 1 {
		t.Fatal("want exactly one container")
	}
	row := containerByID(t, store, id)
	if row.OrgID != "org-1" || row.OwnerID != "u-1" || row.Name != "Name proj-one" || row.Namespace != "ns-proj-one" || row.Status != "ACTIVE" {
		t.Errorf("container does not mirror the database row: %+v", row)
	}
	if row.LegacyID.String != "proj-one" {
		t.Errorf("a made container carries the old id as legacy_id, got %+v", row.LegacyID)
	}
	if syncInt(t, store, `SELECT count(*) FROM projects WHERE id = $1 AND NOT native`, id) != 1 {
		t.Error("a container made for a legacy database is not native")
	}
}

func TestCreateWithNoOrgStillGetsAContainer(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-noorg", "")
	if containerIDOf(t, store, "proj-noorg") == "" {
		t.Fatal("a database with no org still gets a container")
	}
}

func TestCreateRefusedForATakenIdLeavesNoContainerBehind(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-dup", "org-1")
	if err := store.Create(instanceRow("proj-dup", "org-1")); err == nil {
		t.Fatal("a taken id is refused")
	}
	if got := syncInt(t, store, `SELECT count(*) FROM projects`); got != 1 {
		t.Errorf("a refused create left %d containers", got)
	}
}

func TestUpdateCopiesChangedColumnsAndMapsStatus(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-up", "org-1")
	id := containerIDOf(t, store, "proj-up")

	legacyUpdate(t, store, "proj-up", func(inst *domain.DatabaseInstance) { inst.ProjectName, inst.OwnerID = "Renamed", "u-2" })
	if row := containerByID(t, store, id); row.Name != "Renamed" || row.OwnerID != "u-2" {
		t.Errorf("changed columns are not copied: %+v", row)
	}
	for status, want := range map[string]string{"PAUSED": "ACTIVE", "FAILED": "ACTIVE", "PENDING_DELETION": "PENDING_DELETION", "DELETING": "DELETING", "BACKUPS_PENDING_DELETE": "BACKUPS_PENDING_DELETE"} {
		project := "proj-status-" + strings.ToLower(status)
		oldInsert(t, store, project, "org-1")
		legacyUpdate(t, store, project, func(inst *domain.DatabaseInstance) { inst.Status = status })
		if got := containerByID(t, store, containerIDOf(t, store, project)).Status; got != want {
			t.Errorf("status %s maps to %s, got %s", status, want, got)
		}
	}
}

func TestBeginDeletionAndDeletionFailureReachTheContainer(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-teardown", "org-1")
	id := containerIDOf(t, store, "proj-teardown")
	if _, err := store.BeginDeletion("proj-teardown", nil); err != nil {
		t.Fatal(err)
	}
	if got := containerByID(t, store, id).Status; got != "DELETING" {
		t.Errorf("a claimed teardown frees the container's slot: %s", got)
	}
	if err := store.RecordDeletionFailure("proj-teardown", domain.StatusBackupsPendingDelete, "backups", "boom"); err != nil {
		t.Fatal(err)
	}
	if got := containerByID(t, store, id).Status; got != "BACKUPS_PENDING_DELETE" {
		t.Errorf("a failed teardown step is mirrored: %s", got)
	}
}

func TestUpdateOfASecondDatabaseDoesNotTouchTheContainer(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-first", "org-1")
	id := containerIDOf(t, store, "proj-first")
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, container_id)
		VALUES ('db-second', 'org-1', 'u-1', 'ACTIVE', 'Second', 'ns-second', '1Gi', FALSE, $1)`, id)
	legacyUpdate(t, store, "proj-first", func(inst *domain.DatabaseInstance) { inst.ProjectName = "Changed" })
	if got := containerByID(t, store, id).Name; got != "Name proj-first" {
		t.Errorf("a container holding two databases is not mirrored from one of them, name = %q", got)
	}
}

func TestNativeContainerIsNeverMirroredFromItsDatabase(t *testing.T) {
	store := strictStore(t)
	seedOrg(t, store, "org-nat")
	container := containerOnly(t, store, "org-nat", domain.ProjectActive)
	if err := v2InsertDatabase(store, container, instanceRow("proj-nat", "org-nat")); err != nil {
		t.Fatal(err)
	}
	legacyUpdate(t, store, "proj-nat", func(inst *domain.DatabaseInstance) {
		inst.Status, inst.Namespace = string(domain.StatusPendingDeletion), "ns-of-the-database"
	})
	if row := containerByID(t, store, container); row.Status != "ACTIVE" || row.Namespace == "ns-of-the-database" {
		t.Errorf("a native container is not driven by its database: %+v", row)
	}
	if err := store.Delete("proj-nat"); err != nil {
		t.Fatal(err)
	}
	if syncInt(t, store, `SELECT count(*) FROM projects WHERE id = $1`, container) != 1 {
		t.Error("the last database of a native container took the container with it")
	}
}

func TestUpdateNeverOverwritesADeletedContainer(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-gone", "org-1")
	id := containerIDOf(t, store, "proj-gone")
	addContainerApp(t, store, "proj-gone", "a1")
	if err := store.Delete("proj-gone"); err != nil {
		t.Fatal(err)
	}
	if containerByID(t, store, id).Status != "DELETED" {
		t.Fatal("setup: the container should be marked DELETED")
	}
	oldInsert(t, store, "other", "org-1")
	mustExec(t, store, `UPDATE database_instances SET container_id = $1 WHERE project_id = 'other'`, id)
	legacyUpdate(t, store, "other", func(inst *domain.DatabaseInstance) { inst.Status = string(domain.StatusDeleting) })
	if got := containerByID(t, store, id).Status; got != "DELETED" {
		t.Errorf("a database update overwrote a DELETED container with %s", got)
	}
}

func TestDeleteRemovesAnEmptyContainerAndItsLeftoverRows(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-empty", "org-1")
	oldInsert(t, store, "proj-kept", "org-1")
	empty := containerIDOf(t, store, "proj-empty")
	mustExec(t, store, `INSERT INTO credit_paused_services (org_id, kind, project_id, service_id, container_id) VALUES ('org-1', 'database', 'proj-empty', 'proj-empty', $1)`, empty)
	mustExec(t, store, `INSERT INTO abuse_suspension_apps (user_id, project_id, app_id, container_id) VALUES ('u-1', 'proj-empty', 'a1', $1)`, empty)

	if err := store.Delete("proj-empty"); err != nil {
		t.Fatal(err)
	}
	if got := syncInt(t, store, `SELECT count(*) FROM projects`); got != 1 {
		t.Fatalf("the deleted project's container should be gone, %d containers remain", got)
	}
	if rowsOf(t, store, "credit_paused_services", "container_id = '"+empty+"'")+rowsOf(t, store, "abuse_suspension_apps", "container_id = '"+empty+"'") != 0 {
		t.Error("the rows that named the removed container are removed with it")
	}
}

func TestDeleteMarksTheContainerWhileAnAppOrSiteRemains(t *testing.T) {
	seeds := map[string]func(*testing.T, *Store){
		"app": func(t *testing.T, store *Store) { addContainerApp(t, store, "proj-has", "a1") },
		"site": func(t *testing.T, store *Store) {
			mustExec(t, store, `INSERT INTO sites (id, project_id, name, hostname, created_by, container_id) VALUES ('s1', 'proj-has', 'site', 'h.example.test', 'u-1', (SELECT container_id FROM database_instances WHERE project_id = 'proj-has'))`)
		},
	}
	for kind, seed := range seeds {
		t.Run(kind, func(t *testing.T) {
			store := strictStore(t)
			oldInsert(t, store, "proj-has", "org-1")
			id := containerIDOf(t, store, "proj-has")
			seed(t, store)
			if err := store.Delete("proj-has"); err != nil {
				t.Fatal(err)
			}
			row := containerByID(t, store, id)
			if row.Status != "DELETED" || !row.DeletedAt.Valid {
				t.Errorf("the container must be marked DELETED with deleted_at, got %+v", row)
			}
			if syncInt(t, store, `SELECT count(*) FROM container_sync_errors WHERE key = 'proj-has' AND level = 'info'`) != 1 {
				t.Error("marking a container leaves an info row for the runbook")
			}
		})
	}
}

func TestDeleteKeepsTheContainerWhileAnotherDatabaseRemains(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-a", "org-1")
	id := containerIDOf(t, store, "proj-a")
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, container_id)
		VALUES ('db-b', 'org-1', 'u-1', 'ACTIVE', 'B', 'ns-b', '1Gi', FALSE, $1)`, id)
	if err := store.Delete("proj-a"); err != nil {
		t.Fatal(err)
	}
	if containerByID(t, store, id).Status == "DELETED" {
		t.Error("a container that still holds a database must not be marked deleted")
	}
}

func TestDeleteKeepsTheContainerWhileALogDeletionIsQueued(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-logs", "org-1")
	id := containerIDOf(t, store, "proj-logs")
	mustExec(t, store, `INSERT INTO project_log_deletions (project_id, selector, start_at, end_at, container_id) VALUES ('proj-logs', '{}', now(), now(), $1)`, id)
	if err := store.Delete("proj-logs"); err != nil {
		t.Fatal(err)
	}
	if containerByID(t, store, id).Status != "DELETED" {
		t.Fatal("a queued log deletion is work that needs its container")
	}
	if removed, err := store.SweepDeletedContainers(context.Background()); err != nil || removed != 0 {
		t.Fatalf("the sweep keeps it while the work is queued: %d %v", removed, err)
	}
	mustExec(t, store, `UPDATE project_log_deletions SET state = 'done' WHERE project_id = 'proj-logs'`)
	if removed, err := store.SweepDeletedContainers(context.Background()); err != nil || removed != 1 {
		t.Fatalf("the sweep removes it, and the finished row, once the work is done: %d %v", removed, err)
	}
	if rowsOf(t, store, "project_log_deletions", "project_id = 'proj-logs'") != 0 {
		t.Error("the finished row went with the container")
	}
}

func TestReinsertAfterMarkedDeleteReusesContainer(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-again", "org-1")
	id := containerIDOf(t, store, "proj-again")
	addContainerApp(t, store, "proj-again", "a1")
	if err := store.Delete("proj-again"); err != nil {
		t.Fatal(err)
	}
	oldInsert(t, store, "proj-again", "org-1")
	if got := containerIDOf(t, store, "proj-again"); got != id {
		t.Fatalf("a retry of the same id keeps its apps' container: %s != %s", got, id)
	}
	if row := containerByID(t, store, id); row.Status != "ACTIVE" || row.DeletedAt.Valid {
		t.Errorf("the reuse clears the mark: %+v", row)
	}
	if syncInt(t, store, `SELECT count(*) FROM projects`) != 1 {
		t.Error("a reuse mints nothing")
	}
}

func TestReinsertOrgMismatchMakesAContainerWithoutLegacyId(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-moved", "org-1")
	first := containerIDOf(t, store, "proj-moved")
	addContainerApp(t, store, "proj-moved", "a1")
	if err := store.Delete("proj-moved"); err != nil {
		t.Fatal(err)
	}
	oldInsert(t, store, "proj-moved", "org-2")
	second := containerIDOf(t, store, "proj-moved")
	if second == "" || second == first {
		t.Fatalf("another org must not take over the container: %q vs %q", second, first)
	}
	if containerByID(t, store, second).LegacyID.Valid {
		t.Error("the unique legacy_id is taken: the new container carries none")
	}
	if syncInt(t, store, `SELECT count(*) FROM container_sync_errors WHERE key = 'proj-moved'`) < 1 {
		t.Error("the mismatch is recorded")
	}
}

func TestReinsertWhileALiveDatabaseHoldsTheContainerMakesANewOne(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-live", "org-1")
	first := containerIDOf(t, store, "proj-live")
	mustExec(t, store, `UPDATE database_instances SET project_id = 'proj-renamed' WHERE project_id = 'proj-live'`)
	oldInsert(t, store, "proj-live", "org-1")
	second := containerIDOf(t, store, "proj-live")
	if second == first || containerByID(t, store, second).LegacyID.Valid {
		t.Errorf("a live database holds %s: make a new container without legacy_id, got %s", first, second)
	}
}

func TestContainerParityCountsDriftAndUnresolvedErrors(t *testing.T) {
	store := strictStore(t)
	ctx := context.Background()
	oldInsert(t, store, "proj-ok", "org-1")
	oldInsert(t, store, "proj-drift", "org-1")
	clean, err := store.ContainerParity(ctx)
	if err != nil || !clean.Clean() {
		t.Fatalf("rows written by the store agree with their containers: %+v %v", clean, err)
	}
	mustExec(t, store, `UPDATE projects SET name = 'edited behind the back' WHERE legacy_id = 'proj-drift'`)
	got, err := store.ContainerParity(ctx)
	if err != nil || got.Drift != 1 {
		t.Errorf("drift is counted once: %+v %v", got, err)
	}
	mustExec(t, store, `INSERT INTO container_sync_errors (trigger_name, table_name, key, message, level) VALUES ('legacy', 'database_instances', 'proj-x', 'boom', 'error')`)
	if again, _ := store.ContainerParity(ctx); again.UnresolvedErrors != 1 {
		t.Errorf("an unresolved error row is counted: %+v", again)
	}
}

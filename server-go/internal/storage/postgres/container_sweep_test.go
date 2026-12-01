//go:build integration

package postgres

import (
	"context"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func sweep(t *testing.T, store *Store) int {
	t.Helper()
	removed, err := store.SweepDeletedContainers(context.Background())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return removed
}

func containerExists(t *testing.T, store *Store, id string) bool {
	t.Helper()
	return syncInt(t, store, `SELECT count(*) FROM projects WHERE id = $1`, id) == 1
}

// markedWithApp leaves the old binary's whole-project delete with a container
// its app still holds: T3 marks it DELETED instead of removing it.
func markedWithApp(t *testing.T, store *Store, project string) string {
	t.Helper()
	oldInsert(t, store, project, "org-1")
	id := containerIDOf(t, store, project)
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ($1, 'a1', 'app', 'RUNNING', '{}')`, project)
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = $1`, project)
	if containerByID(t, store, id).Status != "DELETED" {
		t.Fatal("setup: the container should be marked DELETED")
	}
	return id
}

func TestSweepRemovesOrphanContainerRows(t *testing.T) {
	store := testStore(t)
	id := markedWithApp(t, store, "proj-orphan")

	if got := sweep(t, store); got != 0 || !containerExists(t, store, id) {
		t.Fatalf("a marked container whose app remains stays: removed %d", got)
	}
	mustExec(t, store, `DELETE FROM apps WHERE project_id = 'proj-orphan'`)
	if got := sweep(t, store); got != 1 {
		t.Fatalf("removed %d, want the one marked row", got)
	}
	if containerExists(t, store, id) {
		t.Fatal("the marked container with no app or site left should be gone")
	}
}

func TestSweepKeepsMarkedContainerWhileASiteRemains(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-site", "org-1")
	id := containerIDOf(t, store, "proj-site")
	mustExec(t, store, `INSERT INTO sites (id, project_id, name, hostname, created_by) VALUES ('s1', 'proj-site', 'site', 'h.sweep.test', 'u-1')`)
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-site'`)

	if got := sweep(t, store); got != 0 || !containerExists(t, store, id) {
		t.Fatalf("a site still holds the container: removed %d", got)
	}
}

func TestSweepKeepsEmptyNewStyleProject(t *testing.T) {
	store := testStore(t)
	seedOrg(t, store, "org-new")
	id := containerOnly(t, store, "org-new", domain.ProjectActive)

	if sweep(t, store) != 0 || !containerExists(t, store, id) {
		t.Fatal("a new-style project with no database yet is a real project")
	}
}

func TestSweepKeepsLegacyEmptyProject(t *testing.T) {
	store := testStore(t)
	seedOrg(t, store, "org-legacy")
	mustExec(t, store, `INSERT INTO projects (id, org_id, owner_id, name, namespace, status, legacy_id)
		VALUES ('prj-legacyaaaaaa', 'org-legacy', 'owner-org-legacy', 'Legacy', 'ns-legacy', 'ACTIVE', 'proj-legacy')`)

	if sweep(t, store) != 0 || !containerExists(t, store, "prj-legacyaaaaaa") {
		t.Fatal("a legacy project a user emptied keeps its slot; legacy_id is never the sweep's test")
	}
}

func TestSweepNeverTouchesContainerMidTeardown(t *testing.T) {
	store := testStore(t)
	seedOrg(t, store, "org-td")
	for _, status := range []domain.ProjectStatus{"PENDING_DELETION", "DELETING", "BACKUPS_PENDING_DELETE"} {
		id := containerOnly(t, store, "org-td", status)
		if sweep(t, store) != 0 || !containerExists(t, store, id) {
			t.Fatalf("a container in %s is mid-teardown and the sweep skips it", status)
		}
	}
}

func TestSweepRemovesT3MarkedRowLeftInDeletingStatus(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-teardown", "org-1")
	id := containerIDOf(t, store, "proj-teardown")
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-teardown', 'a1', 'app', 'RUNNING', '{}')`)
	mustExec(t, store, `UPDATE database_instances SET status = 'DELETING' WHERE project_id = 'proj-teardown'`)
	if containerByID(t, store, id).Status != "DELETING" {
		t.Fatal("setup: T2 copies the teardown status onto the container")
	}
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-teardown'`)
	mustExec(t, store, `DELETE FROM apps WHERE project_id = 'proj-teardown'`)

	if sweep(t, store) != 1 || containerExists(t, store, id) {
		t.Fatal("T3 marked the row DELETED, so the sweep must not skip it for the teardown status T2 had copied")
	}
}

// A sweep and the old binary re-creating the same project at the same moment:
// whoever wins, the database never points at a container that is not there.
func TestSweepAndReinsertRaceLeaveNoDanglingContainerId(t *testing.T) {
	store := testStore(t)
	for round := 0; round < 25; round++ {
		project := "proj-race"
		id := markedWithApp(t, store, project)
		mustExec(t, store, `DELETE FROM apps WHERE project_id = $1`, project)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); sweep(t, store) }()
		go func() { defer wg.Done(); oldInsert(t, store, project, "org-1") }()
		wg.Wait()

		got := containerIDOf(t, store, project)
		if got == "" || !containerExists(t, store, got) {
			t.Fatalf("round %d: database points at %q, which is not a container (marked was %s)", round, got, id)
		}
		mustExec(t, store, `DELETE FROM database_instances WHERE project_id = $1`, project)
		mustExec(t, store, `DELETE FROM projects WHERE id = $1`, got)
	}
	if errors := syncInt(t, store, `SELECT count(*) FROM container_sync_errors WHERE level = 'error'`); errors != 0 {
		t.Fatalf("the race raised %d sync errors", errors)
	}
}

func TestParityCheckCountsDanglingContainerIds(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-dangle", "org-1")
	mustExec(t, store, `UPDATE database_instances SET container_id = 'prj-aaaaaaaaaaaa' WHERE project_id = 'proj-dangle'`)

	parity, err := store.ContainerParity(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if parity.DanglingContainerID != 1 || parity.Clean() {
		t.Fatalf("a database pointing at a missing container is counted: %+v", parity)
	}
}

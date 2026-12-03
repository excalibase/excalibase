//go:build integration

package postgres

import (
	"context"
	"regexp"
	"sort"
	"strings"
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

// T3 keeps a container by project_id or container_id, so the sweep must too: an app the
// previous binary wrote before its container id was filled still holds the container.
func TestSweepKeepsContainerWhoseAppHasNoContainerIdYet(t *testing.T) {
	store := testStore(t)
	id := markedWithApp(t, store, "proj-nullcid")
	mustExec(t, store, `UPDATE apps SET container_id = NULL WHERE project_id = 'proj-nullcid'`)

	if got := sweep(t, store); got != 0 || !containerExists(t, store, id) {
		t.Fatalf("an app matched by project_id holds the container: removed %d", got)
	}
}

func TestSweepKeepsContainerWhoseSiteHasNoContainerIdYet(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-nullsite", "org-1")
	id := containerIDOf(t, store, "proj-nullsite")
	mustExec(t, store, `INSERT INTO sites (id, project_id, name, hostname, created_by) VALUES ('s1', 'proj-nullsite', 'site', 'h.nullsite.test', 'u-1')`)
	mustExec(t, store, `UPDATE sites SET container_id = NULL WHERE project_id = 'proj-nullsite'`)
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-nullsite'`)

	if sweep(t, store) != 0 || !containerExists(t, store, id) {
		t.Fatal("a site matched by project_id holds the container")
	}
}

// What can hold a marked container is exactly this: apps, sites, and the rows of services.
// History and bookkeeping tables (network samples, members, logs) never keep a container alive,
// or one 32-day-old row would block its org's deletion for a month.
func TestSweepBlocksOnExactlyAppsSitesAndServiceTables(t *testing.T) {
	found := regexp.MustCompile(`FROM (\w+) t WHERE`).FindAllStringSubmatch(deleteMarkedContainerSQL, -1)
	var got []string
	for _, match := range found {
		got = append(got, match[1])
	}
	sort.Strings(got)
	want := []string{"apps", "service_backups", "service_metrics", "service_pauses", "sites"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("the sweep is blocked by %v, want exactly %v", got, want)
	}
}

func TestSweepRemovesContainerWhoseOnlyLeftoverIsHistory(t *testing.T) {
	store := testStore(t)
	id := markedWithApp(t, store, "proj-history")
	mustExec(t, store, `INSERT INTO app_net_hourly (project_id, app_id, hour, samples, avg_rx_bps, avg_tx_bps, max_tx_bps, max_instance_tx_bps) VALUES ('proj-history', 'a1', now(), 1, 1, 1, 1, 1)`)
	mustExec(t, store, `DELETE FROM apps WHERE project_id = 'proj-history'`)

	if sweep(t, store) != 1 || containerExists(t, store, id) {
		t.Fatal("a history row of a deleted app must not keep the container")
	}
}

func TestSweepKeepsContainerWithAServiceBackup(t *testing.T) {
	store := testStore(t)
	id := markedWithApp(t, store, "proj-backup")
	mustExec(t, store, `DELETE FROM apps WHERE project_id = 'proj-backup'`)
	mustExec(t, store, `INSERT INTO service_backups (id, container_id, kind, service_id, status) VALUES ('bk-sweep', $1, 'valkey', 'v1', 'COMPLETED')`, id)

	if sweep(t, store) != 0 || !containerExists(t, store, id) {
		t.Fatal("a backup record holds the container: the data it protects has no home without it")
	}
}

func TestServiceTablesRestrictDeletingTheirContainer(t *testing.T) {
	store := testStore(t)
	container := serviceContainer(t, store, "org-restrict")
	mustExec(t, store, `INSERT INTO service_metrics (container_id, kind, service_id) VALUES ($1, 'valkey', 'v1')`, container)
	if _, err := store.db.Exec(`DELETE FROM projects WHERE id = $1`, container); err == nil {
		t.Fatal("deleting a container that still has service rows must be refused")
	}
}

// One row that cannot be removed never stops the rest.
func TestSweepContinuesPastARowThatFails(t *testing.T) {
	store := testStore(t)
	first := markedWithApp(t, store, "proj-stuck")
	second := markedWithApp(t, store, "proj-fine")
	// The sweep goes in id order: the one it meets first is the one that fails.
	stuck, fine := min(first, second), max(first, second)
	mustExec(t, store, `DELETE FROM apps WHERE project_id IN ('proj-stuck', 'proj-fine')`)
	mustExec(t, store, `CREATE FUNCTION test_refuse_stuck() RETURNS trigger AS $$
		BEGIN IF OLD.id = '`+stuck+`' THEN RAISE EXCEPTION 'refused by test'; END IF; RETURN OLD; END $$ LANGUAGE plpgsql`)
	mustExec(t, store, `CREATE TRIGGER test_refuse BEFORE DELETE ON projects FOR EACH ROW EXECUTE FUNCTION test_refuse_stuck()`)

	removed, err := store.SweepDeletedContainers(context.Background())
	if err == nil {
		t.Error("the failed row is reported")
	}
	if removed != 1 || containerExists(t, store, fine) || !containerExists(t, store, stuck) {
		t.Fatalf("removed %d: the other row must still go", removed)
	}
}

func TestStuckServicesListsTheAppsAndSitesAMarkedContainerStillHolds(t *testing.T) {
	store := testStore(t)
	id := markedWithApp(t, store, "proj-stuck-list")
	mustExec(t, store, `INSERT INTO sites (id, project_id, name, hostname, created_by, container_id) VALUES ('s1', 'proj-stuck-list', 'site', 'h.stuck.test', 'u-1', $1)`, id)
	stuck, err := store.StuckServices(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, service := range stuck {
		got[service.Kind] = service.ProjectID + "/" + service.ID
	}
	if got["app"] != "proj-stuck-list/a1" || got["site"] != "proj-stuck-list/s1" || len(stuck) != 2 {
		t.Fatalf("stuck services %+v", stuck)
	}
	other, err := store.StuckServices(context.Background(), "prj-aaaaaaaaaaaa")
	if err != nil || len(other) != 0 {
		t.Fatalf("another container holds nothing of this one's: %+v %v", other, err)
	}
}

func TestClearDerivedRowsLeavesBackupsAndOnlyActsOnAMarkedContainer(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	id := markedWithApp(t, store, "proj-derived")
	mustExec(t, store, `DELETE FROM apps WHERE project_id = 'proj-derived'`)
	mustExec(t, store, `INSERT INTO service_metrics (container_id, kind, service_id) VALUES ($1, 'valkey', 'v1')`, id)
	mustExec(t, store, `INSERT INTO service_pauses (org_id, container_id, kind, service_id) VALUES ('org-1', $1, 'valkey', 'v1')`, id)
	mustExec(t, store, `INSERT INTO service_backups (id, container_id, kind, service_id, status) VALUES ('bk-keep', $1, 'valkey', 'v1', 'COMPLETED')`, id)

	live := containerOnly(t, store, "org-1", domain.ProjectActive)
	mustExec(t, store, `INSERT INTO service_metrics (container_id, kind, service_id) VALUES ($1, 'valkey', 'v2')`, live)
	if err := store.ClearDerivedRows(ctx, live); err != nil {
		t.Fatal(err)
	}
	if syncInt(t, store, `SELECT count(*) FROM service_metrics WHERE container_id = $1`, live) != 1 {
		t.Fatal("a container that is not marked DELETED keeps its metrics")
	}

	if err := store.ClearDerivedRows(ctx, id); err != nil {
		t.Fatal(err)
	}
	if syncInt(t, store, `SELECT count(*) FROM service_metrics WHERE container_id = $1`, id) != 0 ||
		syncInt(t, store, `SELECT count(*) FROM service_pauses WHERE container_id = $1`, id) != 0 {
		t.Fatal("a marked container's metrics and pauses go")
	}
	backups, err := store.HoldingBackups(ctx, id)
	if err != nil || len(backups) != 1 || backups[0] != "bk-keep" {
		t.Fatalf("the backup is never deleted: %v %v", backups, err)
	}
	if sweep(t, store) != 0 || !containerExists(t, store, id) {
		t.Fatal("a backup holds the container until it is deleted its own way")
	}
	mustExec(t, store, `DELETE FROM service_backups WHERE id = 'bk-keep'`)
	if sweep(t, store) != 1 || containerExists(t, store, id) {
		t.Fatal("once the backup is gone the sweep removes the container")
	}
}

func TestStuckServicesListsNothingForAContainerThatIsActiveAgain(t *testing.T) {
	store := testStore(t)
	id := markedWithApp(t, store, "proj-reused")
	oldInsert(t, store, "proj-reused", "org-1")
	if containerByID(t, store, id).Status != "ACTIVE" {
		t.Fatal("setup: the reuse should make the container active")
	}
	stuck, err := store.StuckServices(context.Background(), id)
	if err != nil || len(stuck) != 0 {
		t.Fatalf("an active container's apps are live, not stuck: %+v %v", stuck, err)
	}
	if removed, err := store.SweepContainer(context.Background(), id); err != nil || removed {
		t.Fatalf("an active container is never swept: %v %v", removed, err)
	}
}

func TestSweepContainerRemovesOnlyThatContainer(t *testing.T) {
	store := testStore(t)
	first := markedWithApp(t, store, "proj-sweep-one")
	second := markedWithApp(t, store, "proj-sweep-two")
	mustExec(t, store, `DELETE FROM apps WHERE project_id = 'proj-sweep-one'`)
	removed, err := store.SweepContainer(context.Background(), first)
	if err != nil || !removed || containerExists(t, store, first) || !containerExists(t, store, second) {
		t.Fatalf("removed=%v err=%v: only the named container goes", removed, err)
	}
}

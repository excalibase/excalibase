//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/projectstoretest"
)

// EXC-941 (EXC-764 R2): the project store, the v2 writer and the org guard over containers.

func TestProjectStoreCreateFindDelete(t *testing.T) {
	projectstoretest.Run(t, func(t *testing.T) storage.ProjectWriteStore { return testStore(t) })
}

func TestV2WriterWritesTheContainerAndItsDatabaseTogether(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	project := &domain.Project{OrgID: "org-1", OwnerID: "u-1", Name: "Shop", Namespace: "ns-shop", Status: domain.ProjectActive}
	inst := &domain.DatabaseInstance{ProjectID: "db-v2w", ProjectName: "Shop", OrgID: "org-1", OwnerID: "u-1", Namespace: "ns-shop", StorageSize: "1Gi", Status: "ACTIVE"}

	err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, project); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, inst, project.ID)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := syncInt(t, store, `SELECT count(*) FROM projects`); got != 1 {
		t.Fatalf("only the writer's container exists: %d", got)
	}
	if got := containerIDOf(t, store, "db-v2w"); got != project.ID {
		t.Errorf("the database is inside the container the writer made: %q, want %q", got, project.ID)
	}
	if syncInt(t, store, `SELECT count(*) FROM container_sync_errors`) != 0 {
		t.Error("a v2 write raised a sync error")
	}
}

func TestV2WriterSetsTheContainerOfTheDatabaseItInserts(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	project := &domain.Project{OrgID: "org-1", Name: "Shop", Status: domain.ProjectActive}
	inst := &domain.DatabaseInstance{ProjectID: "db-link", OrgID: "org-1", Namespace: "ns", StorageSize: "1Gi", Status: "ACTIVE"}
	err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, project); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, inst, project.ID)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := containerIDOf(t, store, "db-link"); got != project.ID {
		t.Fatalf("database row points at %q, want %q", got, project.ID)
	}
}

// Two sessions write the same project at once, one through the old SQL the previous binary
// runs, one through the v2 writer; both lock the database row first, then the container.
func TestRollingDeployTwoSessionsNoDeadlockNoDrift(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	oldInsert(t, store, "proj-roll", "org-1")
	container := containerIDOf(t, store, "proj-roll")

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	run := func(write func(i int) error) {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			if err := write(i); err != nil {
				errs <- err
				return
			}
		}
	}
	wg.Add(2)
	go run(func(i int) error {
		_, err := store.seed().ExecContext(ctx, `UPDATE database_instances SET project_name = $1 WHERE project_id = 'proj-roll'`, fmt.Sprintf("old-%d", i))
		return err
	})
	go run(func(i int) error {
		name := fmt.Sprintf("new-%d", i)
		return store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
			inst, err := store.FindByProjectID("proj-roll")
			if err != nil {
				return err
			}
			inst.ProjectName = name
			if err := w.UpdateDatabase(ctx, inst); err != nil {
				return err
			}
			return w.UpdateProject(ctx, &domain.Project{ID: container, OrgID: "org-1", OwnerID: "u-1", Name: name, Namespace: "ns-proj-roll", Status: domain.ProjectActive})
		})
	})
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("a session failed (a deadlock shows here): %v", err)
	}
	if syncInt(t, store, `SELECT count(*) FROM container_sync_errors`) != 0 {
		t.Error("the race raised sync errors")
	}
	if got, want := containerByID(t, store, container).Name, syncString(t, store, `SELECT project_name FROM database_instances WHERE project_id = 'proj-roll'`); got != want {
		t.Errorf("drift: container %q, database %q", got, want)
	}
}

func seedOrg(t *testing.T, store *Store, org string) {
	t.Helper()
	mustExec(t, store, `INSERT INTO users (id, username, email, password_hash, role, active, kind) VALUES ($1, $1, $1 || '@x.test', 'x', 'user', TRUE, 'human') ON CONFLICT DO NOTHING`, "owner-"+org)
	mustExec(t, store, `INSERT INTO orgs (id, name, slug, owner_id) VALUES ($1, $1, $1, $2)`, org, "owner-"+org)
}

func orgDeleteError(store *Store, org string) error {
	_, err := store.seed().Exec(`DELETE FROM orgs WHERE id = $1`, org)
	return err
}

func orgExists(t *testing.T, store *Store, org string) bool {
	t.Helper()
	return syncInt(t, store, `SELECT count(*) FROM orgs WHERE id = $1`, org) == 1
}

func containerOnly(t *testing.T, store *Store, org string, status domain.ProjectStatus) string {
	t.Helper()
	project := &domain.Project{OrgID: org, OwnerID: "owner-" + org, Name: "Empty", Namespace: "ns-" + org, Status: status}
	if err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error { return w.CreateProject(context.Background(), project) }); err != nil {
		t.Fatal(err)
	}
	return project.ID
}

func TestOrgDeleteRefusedWithEmptyContainer(t *testing.T) {
	store := testStore(t)
	seedOrg(t, store, "org-e")
	containerOnly(t, store, "org-e", domain.ProjectActive)
	if err := orgDeleteError(store, "org-e"); err == nil {
		t.Fatal("an org with an empty container must not be deleted")
	}
	if !orgExists(t, store, "org-e") {
		t.Fatal("the refused delete removed the org")
	}
}

func TestOrgDeleteAfterContainerDeleted(t *testing.T) {
	store := testStore(t)
	seedOrg(t, store, "org-d")
	id := containerOnly(t, store, "org-d", domain.ProjectActive)
	if err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error { return w.DeleteProject(context.Background(), id) }); err != nil {
		t.Fatal(err)
	}
	if err := orgDeleteError(store, "org-d"); err != nil {
		t.Fatalf("with no container left the org goes: %v", err)
	}
}

func TestOrgDeleteRefusedDuringContainerTeardown(t *testing.T) {
	for _, status := range []domain.ProjectStatus{domain.ProjectPendingDeletion, domain.ProjectDeleting, domain.ProjectDeleted} {
		t.Run(string(status), func(t *testing.T) {
			store := testStore(t)
			seedOrg(t, store, "org-t")
			containerOnly(t, store, "org-t", status)
			if err := orgDeleteError(store, "org-t"); err == nil {
				t.Fatalf("an org whose container is %s must not be deleted", status)
			}
		})
	}
}

func TestOrgDeleteRefusedWhileBackupsPendingDelete(t *testing.T) {
	store := testStore(t)
	seedOrg(t, store, "org-b")
	containerOnly(t, store, "org-b", domain.ProjectBackupsPendingDelete)
	if err := orgDeleteError(store, "org-b"); err == nil {
		t.Fatal("an org whose backups are still being deleted must not be deleted")
	}
}

func TestOrgCascadeNeverReachesDatabaseRows(t *testing.T) {
	store := testStore(t)
	seedOrg(t, store, "org-c")
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at)
		VALUES ('proj-keep', 'org-c', 'u-1', 'ACTIVE', 'Keep', 'ns-keep', '1Gi', FALSE, NOW())`)
	if err := orgDeleteError(store, "org-c"); err == nil {
		t.Fatal("the org still has a project")
	}
	if syncInt(t, store, `SELECT count(*) FROM database_instances WHERE project_id = 'proj-keep'`) != 1 {
		t.Fatal("a refused org delete removed a database row")
	}
	if syncInt(t, store, `SELECT count(*) FROM projects WHERE org_id = 'org-c'`) != 1 {
		t.Fatal("a refused org delete removed the container")
	}
}

func TestContainerNeedsALiveOrg(t *testing.T) {
	store := testStore(t)
	mustExec(t, store, `ALTER TABLE projects ENABLE TRIGGER projects_require_org`)
	if _, err := store.seed().Exec(`INSERT INTO projects (id, org_id) VALUES ('prj-dddddddddddd', 'org-missing')`); err == nil {
		t.Fatal("a container in an org that does not exist must be refused")
	}
	if _, err := store.seed().Exec(`INSERT INTO projects (id, org_id) VALUES ('prj-eeeeeeeeeeee', '')`); err != nil {
		t.Fatalf("an empty org id stays allowed, like on database rows: %v", err)
	}
	seedOrg(t, store, "org-live")
	if _, err := store.seed().Exec(`INSERT INTO projects (id, org_id) VALUES ('prj-ffffffffffff', 'org-live')`); err != nil {
		t.Fatalf("a container in a live org: %v", err)
	}
}

func TestT1MintedContainerCarriesLegacyId(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-legacy", "org-1")
	if got := containerByID(t, store, containerIDOf(t, store, "proj-legacy")).LegacyID; !got.Valid || got.String != "proj-legacy" {
		t.Fatalf("legacy_id = %+v", got)
	}
}

// A deleted key is never inserted again, by the same org or another (EXC-975), so a container is never reused through its key.
func TestReinsertOfADeletedKeyIsRefusedForAnyOrg(t *testing.T) {
	store := testStore(t)
	for _, org := range []string{"org-1", "org-2"} {
		oldInsert(t, store, "proj-r-"+org, "org-1")
		mustExec(t, store, `DELETE FROM database_instances WHERE project_id = $1`, "proj-r-"+org)
		if err := store.Create(instanceRow("proj-r-"+org, org)); !errors.Is(err, storage.ErrDatabaseKeyRetired) {
			t.Errorf("re-insert into %s: got %v, want ErrDatabaseKeyRetired", org, err)
		}
	}
}

// A minted id that is already taken is minted again; the writer's transaction stays usable.
func TestMintedIdClashIsMintedAgain(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustExec(t, store, `INSERT INTO projects (id, org_id) VALUES ('prj-aaaaaaaaaaaa', 'org-1')`)
	mustExec(t, store, `CREATE SEQUENCE mint_calls`)
	mustExec(t, store, `CREATE OR REPLACE FUNCTION container_mint_id() RETURNS TEXT AS $$
		SELECT CASE WHEN nextval('mint_calls') = 1 THEN 'prj-aaaaaaaaaaaa' ELSE 'prj-bbbbbbbbbbbb' END $$ LANGUAGE sql`)

	project := &domain.Project{OrgID: "org-1", Name: "Again", Status: domain.ProjectActive}
	if err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, project) }); err != nil {
		t.Fatalf("a clash on a minted id is retried: %v", err)
	}
	if project.ID != "prj-bbbbbbbbbbbb" {
		t.Fatalf("the second minted id is used, got %q", project.ID)
	}
}

// The map the policy-filtered database list is decided by: every database to the container that holds it, in one read.
func TestDatabaseContainersMapsEveryDatabaseToItsContainer(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	project := &domain.Project{OrgID: "org-1", Name: "Shop", Status: domain.ProjectActive}
	err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, project); err != nil {
			return err
		}
		for _, id := range []string{"db-map-a", "db-map-b"} {
			inst := &domain.DatabaseInstance{ProjectID: id, OrgID: "org-1", Namespace: "ns", StorageSize: "1Gi", Status: "ACTIVE"}
			if err := w.InsertDatabase(ctx, inst, project.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.DatabaseContainers(ctx)
	if err != nil || len(got) != 2 || got["db-map-a"] != project.ID || got["db-map-b"] != project.ID {
		t.Fatalf("DatabaseContainers = %v, %v; want both databases in %s", got, err, project.ID)
	}
}

// A database that cannot be reached is an error, never "not found" and never an empty list.
func TestProjectStoreReportsAnUnreachableDatabase(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if err := store.db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FindProject(ctx, "prj-aaaaaaaaaaaa"); err == nil || errors.Is(err, storage.ErrContainerNotFound) {
		t.Errorf("FindProject: %v", err)
	}
	if _, err := store.ProjectForDatabase(ctx, "db-x"); err == nil || errors.Is(err, storage.ErrContainerNotFound) {
		t.Errorf("ProjectForDatabase: %v", err)
	}
	if _, err := store.ProjectsOfOrg(ctx, "org-1"); err == nil {
		t.Error("ProjectsOfOrg must fail")
	}
	if _, err := store.DatabaseContainers(ctx); err == nil {
		t.Error("DatabaseContainers must fail")
	}
	if _, err := store.DatabasesInProject(ctx, "prj-aaaaaaaaaaaa"); err == nil {
		t.Error("DatabasesInProject must fail")
	}
	if err := store.WithV2Writer(ctx, func(storage.ProjectWriter) error { return nil }); err == nil {
		t.Error("WithV2Writer must fail")
	}
}

func TestV2WriterRefusesADatabaseIdThatIsTaken(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	inst := &domain.DatabaseInstance{ProjectID: "db-dup", OrgID: "org-1", Namespace: "ns", StorageSize: "1Gi", Status: "ACTIVE"}
	err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		container := &domain.Project{OrgID: "org-1", Name: "Dup", Status: domain.ProjectActive}
		if err := w.CreateProject(ctx, container); err != nil {
			return err
		}
		if err := w.InsertDatabase(ctx, inst, container.ID); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, inst, container.ID)
	})
	if !errors.Is(err, storage.ErrProjectExists) {
		t.Fatalf("a second insert of the same database id: %v", err)
	}
	if syncInt(t, store, `SELECT count(*) FROM database_instances WHERE project_id = 'db-dup'`) != 0 {
		t.Error("the failed write left a database row")
	}
}

// The v2 mark is transaction-local. Pinned to one pooled connection, the next
// statement on it after a v2 write is the old binary's, and it must still get a container.
func TestV2MarkDoesNotOutliveItsTransaction(t *testing.T) {
	store := testStore(t)
	store.db.SetMaxOpenConns(1)
	ctx := context.Background()
	project := &domain.Project{OrgID: "org-1", Name: "Mark", Status: domain.ProjectActive}

	assertClean := func(when, databaseID string) {
		t.Helper()
		if got := syncString(t, store, `SELECT current_setting('excalibase.writer', true)`); got != "" {
			t.Fatalf("%s: the v2 mark is still set on the connection: %q", when, got)
		}
		oldInsert(t, store, databaseID, "org-1")
		if containerIDOf(t, store, databaseID) == "" {
			t.Fatalf("%s: an old-path insert on the same connection got no container", when)
		}
	}

	if err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, project) }); err != nil {
		t.Fatal(err)
	}
	assertClean("after a committed v2 write", "proj-after-commit")

	boom := errors.New("boom")
	if err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, &domain.Project{OrgID: "org-1", Name: "Fails", Status: domain.ProjectActive}); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("the callback's error comes back: %v", err)
	}
	assertClean("after a failed v2 write", "proj-after-failure")
}

// CreateProject takes the lock DeleteOrg takes. Without it, the container is inserted
// while the delete's check cannot see it, and the org goes with a container left in it.
func TestCreateProjectAndDeleteOrgNeverLeaveAContainerInADeletedOrg(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedOrg(t, store, "org-race")
	inserted := make(chan struct{})
	deleted := make(chan error, 1)

	createErr := make(chan error, 1)
	go func() {
		createErr <- store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
			if err := w.CreateProject(ctx, &domain.Project{OrgID: "org-race", Name: "Race", Status: domain.ProjectActive}); err != nil {
				return err
			}
			close(inserted)
			// Give a delete that is not held back by the lock the chance to finish first.
			time.Sleep(500 * time.Millisecond)
			return nil
		})
	}()
	select {
	case <-inserted:
	case err := <-createErr:
		t.Fatalf("the create ended before it inserted: %v", err)
	}
	go func() { deleted <- store.DeleteOrg(ctx, "org-race") }()

	if err := <-createErr; err != nil {
		t.Fatalf("create: %v", err)
	}
	deleteErr := <-deleted
	if !errors.Is(deleteErr, storage.ErrOrgHasProjects) {
		t.Errorf("the delete waits for the create, then sees its container: %v", deleteErr)
	}
	if !orgExists(t, store, "org-race") && syncInt(t, store, `SELECT count(*) FROM projects WHERE org_id = 'org-race'`) != 0 {
		t.Fatal("a container is left in a deleted org")
	}
	if !orgExists(t, store, "org-race") {
		t.Error("the org was deleted with a container being created in it")
	}
}

func v2InsertDatabase(store *Store, container string, inst *domain.DatabaseInstance) error {
	ctx := context.Background()
	return store.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.InsertDatabase(ctx, inst, container) })
}

func v2UpdateDatabase(store *Store, inst *domain.DatabaseInstance) error {
	ctx := context.Background()
	return store.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.UpdateDatabase(ctx, inst) })
}

func TestV2InsertDatabaseOverBudgetIsRefused(t *testing.T) {
	store, org := budgetOrg(t, 500)
	newDatabase(t, store, "proj-v2-live", org)
	container := containerOnly(t, store, org, domain.ProjectActive)
	if err := v2InsertDatabase(store, container, instanceRow("proj-v2-over", org)); !isRefusal(err) {
		t.Fatalf("a second 0.5 vCPU database on 0.5 vCPU: %v", err)
	}
	if got, _ := store.FindByProjectID("proj-v2-over"); got != nil {
		t.Fatal("a refused insert must leave no row")
	}
}

func TestV2InsertDatabaseWithRoomIsAdmittedAndLinked(t *testing.T) {
	store, org := budgetOrg(t, 1000)
	container := containerOnly(t, store, org, domain.ProjectActive)
	if err := v2InsertDatabase(store, container, instanceRow("proj-v2-fits", org)); err != nil {
		t.Fatal(err)
	}
	if got := containerIDOf(t, store, "proj-v2-fits"); got != container {
		t.Fatalf("linked to %q, want %q", got, container)
	}
	// The size it holds is recorded, so a later database sees it.
	if err := v2InsertDatabase(store, container, instanceRow("proj-v2-fits2", org)); err != nil {
		t.Fatal(err)
	}
	if err := v2InsertDatabase(store, container, instanceRow("proj-v2-fits3", org)); !isRefusal(err) {
		t.Fatalf("the third no longer fits: %v", err)
	}
}

func TestV2UpdateDatabaseResumeOverBudgetIsRefused(t *testing.T) {
	store, org := budgetOrg(t, 500)
	newDatabase(t, store, "proj-v2-up-live", org)
	sleeper := instanceRow("proj-v2-up-sleep", org)
	sleeper.Status = string(domain.StatusPaused)
	if err := store.Create(sleeper); err != nil {
		t.Fatal(err)
	}
	waking := instanceRow("proj-v2-up-sleep", org)
	waking.Status = string(domain.StatusResuming)
	if err := v2UpdateDatabase(store, waking); !isRefusal(err) {
		t.Fatalf("a resume with no room: %v", err)
	}
	if got, _ := store.FindByProjectID("proj-v2-up-sleep"); got.Status != string(domain.StatusPaused) {
		t.Fatalf("a refused resume stays paused, is %s", got.Status)
	}
}

// A writer whose statements cannot run says so, for every write, rather than going on.
func TestV2WritesReportAStatementThatCannotRun(t *testing.T) {
	store := testStore(t)
	seedOrg(t, store, "org-dead")
	container := containerOnly(t, store, "org-dead", domain.ProjectActive)
	writes := map[string]func(context.Context, storage.ProjectWriter) error{
		"create": func(ctx context.Context, w storage.ProjectWriter) error {
			return w.CreateProject(ctx, &domain.Project{OrgID: "org-dead", Name: "X"})
		},
		"update": func(ctx context.Context, w storage.ProjectWriter) error {
			return w.UpdateProject(ctx, &domain.Project{ID: container, OrgID: "org-dead"})
		},
		"delete": func(ctx context.Context, w storage.ProjectWriter) error { return w.DeleteProject(ctx, container) },
		"insert database": func(ctx context.Context, w storage.ProjectWriter) error {
			return w.InsertDatabase(ctx, instanceRow("proj-dead", "org-dead"), container)
		},
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
				cancel()
				return write(ctx, w)
			})
			if err == nil {
				t.Fatal("a write on a cancelled context must fail")
			}
		})
	}
}

func TestV2UpdateDatabaseOfAnUnknownProjectIsNotFound(t *testing.T) {
	store := testStore(t)
	err := v2UpdateDatabase(store, instanceRow("proj-nobody", "org-none"))
	if !errors.Is(err, storage.ErrProjectNotFound) {
		t.Fatalf("got %v", err)
	}
}

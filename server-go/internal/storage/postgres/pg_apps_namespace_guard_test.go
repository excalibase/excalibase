//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-946: the database that lives in the project's own namespace is deleted last. The store decides,
// in the transaction that starts the deletion, so an add that races it cannot slip past.

// legacyWithSibling is a legacy project (its database in the project's namespace) holding a second database.
func legacyWithSibling(t *testing.T) (*Store, *domain.DatabaseInstance, *domain.DatabaseInstance, string) {
	t.Helper()
	store, org := budgetOrg(t, 4000)
	first := instanceRow("proj-first", org)
	if err := store.Create(first); err != nil {
		t.Fatalf("create the legacy project: %v", err)
	}
	container, err := store.ProjectForDatabase(context.Background(), first.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	second := inNamespace("proj-second", org, org+"-proj-second")
	if err := addMore(store, container.ID, second); err != nil {
		t.Fatalf("add the second database: %v", err)
	}
	return store, first, second, container.ID
}

func setStatus(t *testing.T, store *Store, inst *domain.DatabaseInstance, status domain.ProvisioningStage) error {
	t.Helper()
	inst.Status = string(status)
	return store.Update(inst)
}

func TestStoreRefusesSchedulingTheAppsNamespaceDatabaseWhileASiblingLives(t *testing.T) {
	store, first, second, _ := legacyWithSibling(t)

	if err := setStatus(t, store, first, domain.StatusPendingDeletion); !errors.Is(err, storage.ErrDatabaseHoldsProjectApps) {
		t.Fatalf("schedule the first database: got %v, want ErrDatabaseHoldsProjectApps", err)
	}
	if row, _ := store.FindByProjectID(first.ProjectID); row.Status != "ACTIVE" {
		t.Fatalf("first row is %s after a refused schedule", row.Status)
	}
	if err := setStatus(t, store, second, domain.StatusPendingDeletion); err != nil {
		t.Fatalf("schedule the sibling: %v", err)
	}
	first.Status = "ACTIVE"
	if err := setStatus(t, store, first, domain.StatusPendingDeletion); err != nil {
		t.Fatalf("schedule the first database once every sibling is scheduled: %v", err)
	}
}

func TestStoreRefusesDeletingTheAppsNamespaceDatabaseWhileASiblingLives(t *testing.T) {
	store, first, second, _ := legacyWithSibling(t)

	if _, err := store.BeginDeletion(first.ProjectID, nil); !errors.Is(err, storage.ErrDatabaseHoldsProjectApps) {
		t.Fatalf("delete the first database: got %v, want ErrDatabaseHoldsProjectApps", err)
	}
	if row, _ := store.FindByProjectID(first.ProjectID); row.Status != "ACTIVE" {
		t.Fatalf("first row is %s after a refused delete", row.Status)
	}
	if _, err := store.BeginDeletion(second.ProjectID, nil); err != nil {
		t.Fatalf("delete the sibling: %v", err)
	}
	if _, err := store.BeginDeletion(first.ProjectID, nil); err != nil {
		t.Fatalf("delete the first database while its sibling is being deleted: %v", err)
	}
}

// The first database was scheduled while its sibling was; the sibling's deletion was then cancelled. The
// due delete of the first is refused and it stays scheduled.
func TestStoreRefusesTheDueDeleteWhenASiblingWasCancelled(t *testing.T) {
	store, first, second, _ := legacyWithSibling(t)
	for _, inst := range []*domain.DatabaseInstance{second, first} {
		if err := setStatus(t, store, inst, domain.StatusPendingDeletion); err != nil {
			t.Fatalf("schedule %s: %v", inst.ProjectID, err)
		}
	}
	if err := setStatus(t, store, second, domain.StatusPaused); err != nil {
		t.Fatalf("cancel the sibling: %v", err)
	}

	if _, err := store.BeginDeletion(first.ProjectID, nil); !errors.Is(err, storage.ErrDatabaseHoldsProjectApps) {
		t.Fatalf("due delete: got %v, want ErrDatabaseHoldsProjectApps", err)
	}
	if row, _ := store.FindByProjectID(first.ProjectID); row.Status != string(domain.StatusPendingDeletion) {
		t.Fatalf("first row is %s, want it still scheduled", row.Status)
	}
}

func TestATeardownUnderWayIsNeverRefusedByTheStore(t *testing.T) {
	store, first, _, _ := legacyWithSibling(t)
	if _, err := store.db.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, first.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginDeletion(first.ProjectID, nil); err != nil {
		t.Fatalf("resume a teardown: %v", err)
	}
}

func TestADatabaseInItsOwnNamespaceIsNeverHeldByTheStore(t *testing.T) {
	store, _, second, _ := legacyWithSibling(t)
	if _, err := store.BeginDeletion(second.ProjectID, nil); err != nil {
		t.Fatalf("delete the sibling: %v", err)
	}
}

// addBesideALeavingDatabase puts a legacy project's own database into status (with the pause reason), keeps
// its container ACTIVE so only the database's state can refuse, and adds a database to the project.
func addBesideALeavingDatabase(t *testing.T, status domain.ProvisioningStage, pauseReason string) error {
	t.Helper()
	store, org := budgetOrg(t, 4000)
	first := instanceRow("proj-first", org)
	if err := store.Create(first); err != nil {
		t.Fatal(err)
	}
	container, err := store.ProjectForDatabase(context.Background(), first.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	first.PauseReason = pauseReason
	if err := setStatus(t, store, first, status); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`UPDATE projects SET status = 'ACTIVE' WHERE id = $1`, container.ID); err != nil {
		t.Fatal(err)
	}
	return addMore(store, container.ID, inNamespace("proj-late", org, org+"-proj-late"))
}

func TestNoDatabaseIsAddedWhileTheAppsNamespaceDatabaseLeaves(t *testing.T) {
	leaving := map[string]struct {
		status domain.ProvisioningStage
		reason string
	}{
		"pausing for deletion":      {domain.StatusPausing, pauseReasonDeletion},
		"paused for deletion":       {domain.StatusPaused, pauseReasonDeletion},
		"upgrade left for deletion": {domain.StatusUpgrading, pauseReasonDeletion},
		"scheduled":                 {domain.StatusPendingDeletion, ""},
	}
	for name, state := range leaving {
		t.Run(name, func(t *testing.T) {
			if err := addBesideALeavingDatabase(t, state.status, state.reason); !errors.Is(err, storage.ErrProjectDeleting) {
				t.Fatalf("got %v, want the add refused while the project's own database leaves", err)
			}
		})
	}
}

// A project without a database records its deletion while it reads ACTIVE: an add in that moment is refused, a deletion
// beside another database is too, and the schedule after the record is not.
func TestADeletionRecordedWithoutADatabaseIsGuarded(t *testing.T) {
	record := func(inst *domain.DatabaseInstance) { inst.NoDatabase, inst.PauseReason = true, pauseReasonDeletion }
	t.Run("an add", func(t *testing.T) {
		store, org := budgetOrg(t, 4000)
		bare := instanceRow("proj-bare", org)
		bare.NoDatabase = true
		if err := store.Create(bare); err != nil {
			t.Fatal(err)
		}
		container, err := store.ProjectForDatabase(context.Background(), bare.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		record(bare)
		if err := store.Update(bare); err != nil {
			t.Fatal(err)
		}
		late := inNamespace("proj-late", org, org+"-proj-late")
		if err := addMore(store, container.ID, late); !errors.Is(err, storage.ErrProjectDeleting) {
			t.Fatalf("add: got %v, want ErrProjectDeleting", err)
		}
		if err := setStatus(t, store, bare, domain.StatusPendingDeletion); err != nil {
			t.Fatalf("schedule after the record: %v", err)
		}
	})
	t.Run("beside another database", func(t *testing.T) {
		store, first, _, _ := legacyWithSibling(t)
		record(first)
		if err := store.Update(first); !errors.Is(err, storage.ErrDatabaseHoldsProjectApps) {
			t.Fatalf("record: got %v, want ErrDatabaseHoldsProjectApps", err)
		}
	})
}

// A running database may carry the reason of a deletion that was given up: it refuses nothing.
func TestARunningDatabaseWithAnOldDeletionReasonDoesNotStopAnAdd(t *testing.T) {
	if err := addBesideALeavingDatabase(t, domain.StatusActive, pauseReasonDeletion); err != nil {
		t.Fatalf("add: %v", err)
	}
}

func TestADatabasePausedForAnotherReasonDoesNotStopAnAdd(t *testing.T) {
	if err := addBesideALeavingDatabase(t, domain.StatusPaused, "idle"); err != nil {
		t.Fatalf("add beside an idle-paused database: %v", err)
	}
}

func TestAnUpgradeNotRecordedForDeletionDoesNotStopAnAdd(t *testing.T) {
	if err := addBesideALeavingDatabase(t, domain.StatusUpgrading, ""); err != nil {
		t.Fatalf("add beside an upgrading database: %v", err)
	}
}

// A single-host database's namespace is rewritten to its container id after the insert; its project
// container keeps following it.
func TestASingleHostProjectStillDrivesItsContainerAfterItsNamespaceIsRewritten(t *testing.T) {
	store, org := budgetOrg(t, 4000)
	only := instanceRow("proj-docker", org)
	only.DeploymentMode = domain.ModeDocker
	if err := store.Create(only); err != nil {
		t.Fatal(err)
	}
	only.Namespace = "excalibase-proj-docker-postgres"
	if err := store.Update(only); err != nil {
		t.Fatalf("rewrite the namespace: %v", err)
	}
	only.ProjectName = "renamed"
	if err := setStatus(t, store, only, domain.StatusPendingDeletion); err != nil {
		t.Fatalf("schedule: %v", err)
	}

	container, err := store.ProjectForDatabase(context.Background(), only.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if container.Namespace != only.Namespace || container.Name != "renamed" || container.Status != domain.ProjectPendingDeletion {
		t.Fatalf("container %+v stopped following its only database", container)
	}
}

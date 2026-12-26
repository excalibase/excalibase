//go:build integration

package postgres

import (
	"math"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func stateRow(t *testing.T, store *Store, projectID, status string, change func(*domain.DatabaseInstance)) {
	t.Helper()
	inst := standardRow(projectID, "org-states")
	inst.Status = status
	if change != nil {
		change(inst)
	}
	if err := store.Create(inst); err != nil {
		t.Fatalf("create %s: %v", projectID, err)
	}
}

// entered moves when the row entered its state into the past.
func entered(t *testing.T, store *Store, projectID string, ago time.Duration) {
	t.Helper()
	if _, err := store.db.Exec(`UPDATE database_instances SET state_since = now() - make_interval(secs => $2)
		WHERE project_id = $1`, projectID, ago.Seconds()); err != nil {
		t.Fatal(err)
	}
}

func oldestAges(t *testing.T, store *Store) map[string]float64 {
	t.Helper()
	ages, err := store.OldestStateAges(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return ages
}

func assertAge(t *testing.T, ages map[string]float64, state string, want time.Duration) {
	t.Helper()
	got, found := ages[state]
	if !found || math.Abs(got-want.Seconds()) > 60 {
		t.Errorf("%s = %v (found %v), want about %v", state, got, found, want.Seconds())
	}
}

func rewrite(t *testing.T, store *Store, projectID string, change func(*domain.DatabaseInstance)) {
	t.Helper()
	inst := mustFind(t, store, projectID)
	change(inst)
	inst.UpdatedAt = &domain.FlexTime{Time: time.Now()}
	if err := store.Update(inst); err != nil {
		t.Fatalf("update %s: %v", projectID, err)
	}
}

func TestOldestStateAges(t *testing.T) {
	store := testStore(t)
	provisioning, restoring := domain.StatusProvisioning, string(domain.StatusRestoring)

	if ages := oldestAges(t, store); len(ages) != 0 {
		t.Fatalf("no projects = %v, want nothing", ages)
	}

	stateRow(t, store, "new-build", provisioning, nil)
	assertAge(t, oldestAges(t, store), "creating", 0)

	stateRow(t, store, "old-build", provisioning, nil)
	entered(t, store, "old-build", 2*time.Hour)
	// A build moves updated_at with every stage and step: the age must not follow it.
	rewrite(t, store, "old-build", func(i *domain.DatabaseInstance) {
		i.CurrentStage, i.CurrentStep = domain.StageContainerCreation, "pull image"
	})
	assertAge(t, oldestAges(t, store), "creating", 2*time.Hour)

	stateRow(t, store, "primary", string(domain.StatusActive), nil)
	stateRow(t, store, "replica", provisioning, func(i *domain.DatabaseInstance) {
		i.Kind, i.SourceProjectID = domain.KindReadReplica, "primary"
	})
	entered(t, store, "replica", 5*time.Hour)

	stateRow(t, store, "restore", restoring, nil)
	entered(t, store, "restore", time.Hour)
	stateRow(t, store, "given-up", restoring, nil)
	entered(t, store, "given-up", 30*time.Hour)
	if err := store.RecordRestoreInterrupted("given-up", domain.RestoreStepRestoreStopped, "stopped"); err != nil {
		t.Fatal(err)
	}

	for id, status := range map[string]domain.ProvisioningStage{
		"grace": domain.StatusPendingDeletion, "asleep": domain.StatusPaused, "live": domain.StatusActive,
	} {
		stateRow(t, store, id, string(status), nil)
		entered(t, store, id, 100*time.Hour)
	}

	ages := oldestAges(t, store)
	assertAge(t, ages, "creating", 2*time.Hour)
	assertAge(t, ages, "creating_replica", 5*time.Hour)
	assertAge(t, ages, "restoring", time.Hour)
	// The wait for the customer began when the restore was given up.
	assertAge(t, ages, "restore_interrupted", 0)
	if len(ages) != 4 {
		t.Errorf("ages = %v: a grace period, a pause and a running project are not stuck", ages)
	}

	// Taking an abandoned restore over starts the clock again.
	entered(t, store, "given-up", 30*time.Hour)
	rewrite(t, store, "given-up", func(i *domain.DatabaseInstance) { i.CurrentStep = domain.RestoreStepReplacing })
	entered(t, store, "restore", 0)
	assertAge(t, oldestAges(t, store), "restoring", 0)
}

func TestOldestStateAges_DeletionKeepsItsClockAcrossRetries(t *testing.T) {
	store := testStore(t)
	stateRow(t, store, "going", string(domain.StatusActive), nil)
	entered(t, store, "going", 50*time.Hour)
	if _, err := store.BeginDeletion("going", nil); err != nil {
		t.Fatal(err)
	}
	assertAge(t, oldestAges(t, store), "deleting", 0)

	entered(t, store, "going", 3*time.Hour)
	for _, status := range []domain.ProvisioningStage{domain.StatusDeleting, domain.StatusBackupsPendingDelete} {
		if err := store.RecordDeletionFailure("going", status, "namespace", "still there"); err != nil {
			t.Fatal(err)
		}
		assertAge(t, oldestAges(t, store), "deleting", 3*time.Hour)
	}
	if _, err := store.BeginDeletion("going", nil); err != nil {
		t.Fatal(err)
	}
	assertAge(t, oldestAges(t, store), "deleting", 3*time.Hour)
}

// A retry of a failed build keeps the row's created_at, so only the state's own clock is honest.
func TestOldestStateAges_RetryStartsAgain(t *testing.T) {
	store := testStore(t)
	stateRow(t, store, "again", string(domain.StageFailed), nil)
	entered(t, store, "again", 40*time.Hour)
	rewrite(t, store, "again", func(i *domain.DatabaseInstance) { i.Status = domain.StatusProvisioning })
	assertAge(t, oldestAges(t, store), "creating", 0)
}

// An install that already has a stuck project counts it from the upgrade, never from longer than it was
// there, and the step back down leaves the previous release its own schema.
func TestOldestStateAges_UpgradeCountsFromTheMigration(t *testing.T) {
	ownServer(t)
	store := testStore(t)
	if err := store.migrateTo(208); err != nil {
		t.Fatal(err)
	}
	stateRow(t, store, "already-stuck", domain.StatusProvisioning, func(i *domain.DatabaseInstance) {
		i.CreatedAt = &domain.FlexTime{Time: time.Now().Add(-90 * time.Hour)}
	})
	if err := store.migrateToLatest(); err != nil {
		t.Fatal(err)
	}
	assertAge(t, oldestAges(t, store), "creating", 0)
}

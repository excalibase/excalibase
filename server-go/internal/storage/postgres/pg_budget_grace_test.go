//go:build integration

package postgres

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A replica waiting for its deletion keeps its slot and its disk but no CPU or memory (EXC-1059): a paused
// database of the same org can resume, and cancelling the deletion is admitted like any growth.
func graceOrg(t *testing.T) (*Store, string) {
	t.Helper()
	store, org := budgetOrg(t, 1000)
	newDatabase(t, store, "proj-g-source", org)
	newDatabase(t, store, "proj-g-paused", org)
	moveTo(t, store, "proj-g-paused", domain.StatusPaused)
	replica := instanceRow("proj-g-replica", org)
	replica.Kind, replica.SourceProjectID = domain.KindReadReplica, "proj-g-source"
	if err := store.CreateReplicaWithinLimit(replica, 2); err != nil {
		t.Fatalf("replica: %v", err)
	}
	moveTo(t, store, "proj-g-replica", domain.StatusPendingDeletion)
	return store, org
}

func moveTo(t *testing.T, store *Store, project string, status domain.ProvisioningStage) {
	t.Helper()
	inst, err := store.FindByProjectID(project)
	if err != nil || inst == nil {
		t.Fatalf("find %s: %v", project, err)
	}
	inst.Status = string(status)
	if err := store.Update(inst); err != nil {
		t.Fatalf("%s -> %s: %v", project, status, err)
	}
}

func TestAPausedDatabaseResumesWhileADeletedReplicaWaitsForItsGrace(t *testing.T) {
	store, _ := graceOrg(t)
	moveTo(t, store, "proj-g-paused", domain.StatusActive)
}

func TestCancellingAReplicaDeletionIsRefusedWhenTheBudgetIsFull(t *testing.T) {
	store, _ := graceOrg(t)
	moveTo(t, store, "proj-g-paused", domain.StatusActive)
	inst, _ := store.FindByProjectID("proj-g-replica")
	inst.Status = string(domain.StatusActive)
	if err := store.Update(inst); !isRefusal(err) {
		t.Fatalf("cancel with no room left must be a budget refusal: %v", err)
	}
}

// The functions runtime of a project waiting for its deletion is stopped with it: it holds no CPU or memory.
func TestAFunctionsRuntimeOfAProjectWaitingForDeletionHoldsNoCPU(t *testing.T) {
	store, org := budgetOrg(t, 1000)
	newDatabase(t, store, "proj-g-fn", org)
	if _, err := store.db.Exec(`UPDATE database_instances SET has_functions_runtime = TRUE WHERE project_id = 'proj-g-fn'`); err != nil {
		t.Fatal(err)
	}
	moveTo(t, store, "proj-g-fn", domain.StatusPendingDeletion)
	newDatabase(t, store, "proj-g-a", org)
	if err := store.Create(instanceRow("proj-g-b", org)); err != nil {
		t.Fatalf("a deleted project's functions runtime must not hold CPU: %v", err)
	}
}

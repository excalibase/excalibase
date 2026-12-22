//go:build integration

package postgres

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func failedReplicaOf(t *testing.T, store *Store, project string) {
	t.Helper()
	replica := instanceRow(project, "org-fr")
	replica.Kind, replica.SourceProjectID = domain.KindReadReplica, "proj-fr-src"
	if err := store.CreateReplicaWithinLimit(replica, 1); err != nil {
		t.Fatalf("replica %s: %v", project, err)
	}
	moveTo(t, store, project, domain.StageFailed)
}

// A replica that failed before it was ready frees its slot, as a failed project does (EXC-1096, 1201). One that
// was live and then failed (it has a major upgrade run on file, the rule orgSlotHoldersSQL uses) keeps it.
func TestAFailedReplicaFreesItsSlotUnlessItWasLive(t *testing.T) {
	store := testStore(t)
	newDatabase(t, store, "proj-fr-src", "org-fr")
	failedReplicaOf(t, store, "proj-fr-never")
	if err := store.CreateReplicaWithinLimit(replicaRow("proj-fr-next"), 1); err != nil {
		t.Fatalf("a replica that never became ready must free its slot: %v", err)
	}
	holders, err := store.ReplicaSlotHolders("proj-fr-src")
	if err != nil || len(holders) != 1 || holders[0].ProjectID != "proj-fr-next" {
		t.Fatalf("holders = %v, %v; want only the new replica", holders, err)
	}

	// Control: the same failed replica, once it was live, keeps the slot.
	store = testStore(t)
	newDatabase(t, store, "proj-fr-src", "org-fr")
	failedReplicaOf(t, store, "proj-fr-live")
	mustExec(t, store, `INSERT INTO database_major_upgrades (id, project_id, engine, from_version, to_version, status)
		VALUES ('run-fr', 'proj-fr-live', 'POSTGRESQL', '16', '17', 'FAILED')`)
	if err := store.CreateReplicaWithinLimit(replicaRow("proj-fr-next"), 1); !errors.Is(err, storage.ErrReplicaLimitReached) {
		t.Fatalf("a replica that was live and failed keeps its slot: %v", err)
	}
}

func replicaRow(project string) *domain.DatabaseInstance {
	replica := instanceRow(project, "org-fr")
	replica.Kind, replica.SourceProjectID = domain.KindReadReplica, "proj-fr-src"
	return replica
}

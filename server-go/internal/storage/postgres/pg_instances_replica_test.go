//go:build integration

package postgres

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-956: kind and source are stored and read back; an unset kind is a primary.
func TestInstances_ReplicaKindRoundTripsAndUnsetIsPrimary(t *testing.T) {
	store := testStore(t)
	source := instanceRow("proj-rsrc", "org-replica")
	replica := instanceRow("proj-rrep", "org-replica")
	replica.Kind, replica.SourceProjectID = domain.KindReadReplica, source.ProjectID
	for _, inst := range []*domain.DatabaseInstance{source, replica} {
		if err := store.Create(inst); err != nil {
			t.Fatalf("Create %s: %v", inst.ProjectID, err)
		}
	}
	got, _ := store.FindByProjectID(replica.ProjectID)
	if got == nil || !got.IsReadReplica() || got.SourceProjectID != source.ProjectID {
		t.Fatalf("replica read back as %+v", got)
	}
	primary, _ := store.FindByProjectID(source.ProjectID)
	if primary == nil || primary.IsReadReplica() || primary.SourceProjectID != "" || primary.KindOrDefault() != domain.KindPrimary {
		t.Fatalf("a primary read back as %+v", primary)
	}
}

func TestInstances_AKindThatDisagreesWithItsSourceIsRefused(t *testing.T) {
	store := testStore(t)
	orphan := instanceRow("proj-rorph", "org-replica")
	orphan.Kind = domain.KindReadReplica
	if err := store.Create(orphan); err == nil {
		t.Fatal("a replica with no source was stored")
	}
}

// A replica holds no project slot, so a full org can still add one.
func TestInstances_AReplicaHoldsNoOrgSlot(t *testing.T) {
	store := testStore(t)
	source := instanceRow("proj-slot-src", "org-slot")
	if err := store.CreateWithinOrgLimit(source, 1); err != nil {
		t.Fatalf("first project: %v", err)
	}
	replica := instanceRow("proj-slot-rep", "org-slot")
	replica.Kind, replica.SourceProjectID = domain.KindReadReplica, source.ProjectID
	if err := store.CreateWithinOrgLimit(replica, 1); err != nil {
		t.Fatalf("a replica at the limit: %v", err)
	}
	if held, err := store.CountOrgProjects("org-slot"); err != nil || held != 1 {
		t.Fatalf("slots held = %d (%v), want 1", held, err)
	}
}

// A container holding a replica and a primary would hide the primary's slot, so the mix is refused both ways.
func containerOf(t *testing.T, store *Store, projectID string) string {
	t.Helper()
	var container string
	if err := store.seed().QueryRow(`SELECT container_id FROM database_instances WHERE project_id = $1`, projectID).Scan(&container); err != nil {
		t.Fatalf("container of %s: %v", projectID, err)
	}
	return container
}

func TestInstances_AReplicaAndAPrimaryNeverShareAContainer(t *testing.T) {
	store := testStore(t)
	source := instanceRow("proj-mix-src", "org-mix")
	if err := store.Create(source); err != nil {
		t.Fatal(err)
	}
	replica := instanceRow("proj-mix-rep", "org-mix")
	replica.Kind, replica.SourceProjectID = domain.KindReadReplica, source.ProjectID
	if err := v2InsertDatabase(store, containerOf(t, store, source.ProjectID), replica); !errors.Is(err, storage.ErrReplicaSharesContainer) {
		t.Fatalf("a replica into its source's container: %v, want ErrReplicaSharesContainer", err)
	}
	if err := store.Create(replica); err != nil {
		t.Fatal(err)
	}
	other := instanceRow("proj-mix-other", "org-mix")
	if err := v2InsertDatabase(store, containerOf(t, store, replica.ProjectID), other); !errors.Is(err, storage.ErrReplicaSharesContainer) {
		t.Fatalf("a primary into a replica's container: %v, want ErrReplicaSharesContainer", err)
	}
}

// A replica whose container is gone is still no slot: the branch that counts a database with no live container skips replicas.
func TestInstances_AReplicaWithoutALiveContainerHoldsNoSlot(t *testing.T) {
	store := testStore(t)
	source := instanceRow("proj-orph-src", "org-orph")
	if err := store.Create(source); err != nil {
		t.Fatal(err)
	}
	replica := instanceRow("proj-orph-rep", "org-orph")
	replica.Kind, replica.SourceProjectID = domain.KindReadReplica, source.ProjectID
	if err := store.Create(replica); err != nil {
		t.Fatal(err)
	}
	if _, err := store.seed().Exec(`UPDATE projects SET deleted_at = now() WHERE id = $1`, containerOf(t, store, replica.ProjectID)); err != nil {
		t.Fatal(err)
	}
	if held, err := store.CountOrgProjects("org-orph"); err != nil || held != 1 {
		t.Fatalf("slots held = %d (%v), want 1", held, err)
	}
}

func TestInstances_FindReplicasOfListsOnlyThatSourcesReplicas(t *testing.T) {
	store := testStore(t)
	source := instanceRow("proj-fr-src", "org-fr")
	other := instanceRow("proj-fr-other", "org-fr")
	second := instanceRow("proj-fr-rep2", "org-fr")
	first := instanceRow("proj-fr-rep1", "org-fr")
	stranger := instanceRow("proj-fr-rep-other", "org-fr")
	second.Kind, second.SourceProjectID = domain.KindReadReplica, source.ProjectID
	first.Kind, first.SourceProjectID = domain.KindReadReplica, source.ProjectID
	stranger.Kind, stranger.SourceProjectID = domain.KindReadReplica, other.ProjectID
	for _, inst := range []*domain.DatabaseInstance{source, other, second, first, stranger} {
		if err := store.Create(inst); err != nil {
			t.Fatalf("Create %s: %v", inst.ProjectID, err)
		}
	}
	got, err := store.FindReplicasOf(source.ProjectID)
	if err != nil || len(got) != 2 || got[0].ProjectID != first.ProjectID || got[1].ProjectID != second.ProjectID {
		t.Fatalf("replicas = %v, %v; want rep1 then rep2", got, err)
	}
	if none, err := store.FindReplicasOf(first.ProjectID); err != nil || len(none) != 0 {
		t.Fatalf("a replica has no replicas: %v, %v", none, err)
	}
}

func TestInstances_AReplicaNeedsARealPrimaryOfItsOwnOrg(t *testing.T) {
	store := testStore(t)
	source := instanceRow("proj-so-src", "org-so")
	theirs := instanceRow("proj-so-theirs", "org-so-other")
	middle := instanceRow("proj-so-mid", "org-so")
	middle.Kind, middle.SourceProjectID = domain.KindReadReplica, source.ProjectID
	for _, inst := range []*domain.DatabaseInstance{source, theirs, middle} {
		if err := store.Create(inst); err != nil {
			t.Fatalf("Create %s: %v", inst.ProjectID, err)
		}
	}
	cases := map[string]string{
		"a source that does not exist": "proj-so-missing",
		"another org's source":         theirs.ProjectID,
		"a replica as the source":      middle.ProjectID,
	}
	for name, sourceID := range cases {
		replica := instanceRow("proj-so-rep-"+string(rune('a'+len(name)%20)), "org-so")
		replica.Kind, replica.SourceProjectID = domain.KindReadReplica, sourceID
		if err := store.Create(replica); !errors.Is(err, storage.ErrReplicaSourceInvalid) {
			t.Errorf("%s: %v, want the source refused", name, err)
		}
	}
}

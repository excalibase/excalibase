//go:build integration

package postgres

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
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

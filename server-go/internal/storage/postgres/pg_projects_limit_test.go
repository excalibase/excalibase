//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func createContainerWithinLimit(store *Store, org, name string, limit int) error {
	ctx := context.Background()
	return store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		return w.CreateProjectWithinLimit(ctx, &domain.Project{OrgID: org, OwnerID: "owner-" + org, Name: name, Namespace: "ns-" + name, Status: domain.ProjectActive}, limit)
	})
}

// Containers created through the new call share one slot count: the last slot goes to one racer.
func TestCreateProjectWithinLimit_ConcurrentCreatesTakeOneSlot(t *testing.T) {
	store := testStore(t)
	const limit = 3
	for round := range 5 {
		org := fmt.Sprintf("org-crace%d", round)
		seedOrg(t, store, org)
		for i := 1; i < limit; i++ {
			if err := createContainerWithinLimit(store, org, fmt.Sprintf("seed%d", i), limit); err != nil {
				t.Fatalf("seed: %v", err)
			}
		}
		const racers = 8
		results := raceAtABarrier(racers, func(i int) error {
			return createContainerWithinLimit(store, org, fmt.Sprintf("racer%d", i), limit)
		})
		if admitted, refused := tallyLimitRace(t, results); admitted != 1 || refused != racers-1 {
			t.Fatalf("round %d: admitted %d, refused %d; want 1 and %d", round, admitted, refused, racers-1)
		}
		if held, err := store.CountOrgProjects(org); err != nil || held != limit {
			t.Fatalf("round %d: the org holds %d slots (%v), want %d", round, held, err, limit)
		}
	}
}

// An empty container and a database made the old way (which gets its container from a trigger)
// race for one org's last slot: exactly one wins, whichever path it took.
func TestCreateProjectWithinLimit_RacesTheOldDatabasePathForTheLastSlot(t *testing.T) {
	store := testStore(t)
	const limit = 2
	for round := range 5 {
		org := fmt.Sprintf("org-mixed%d", round)
		if err := store.Create(instanceRow(fmt.Sprintf("proj-mx%d-seed", round), org)); err != nil {
			t.Fatalf("seed: %v", err)
		}
		const racers = 8
		results := raceAtABarrier(racers, func(i int) error {
			if i%2 == 0 {
				return createContainerWithinLimit(store, org, fmt.Sprintf("empty%d", i), limit)
			}
			return store.CreateWithinOrgLimit(instanceRow(fmt.Sprintf("proj-mx%d-old%d", round, i), org), limit)
		})
		if admitted, refused := tallyLimitRace(t, results); admitted != 1 || refused != racers-1 {
			t.Fatalf("round %d: admitted %d, refused %d; want 1 and %d", round, admitted, refused, racers-1)
		}
		if held, err := store.CountOrgProjects(org); err != nil || held != limit {
			t.Fatalf("round %d: the org holds %d slots (%v), want %d", round, held, err, limit)
		}
	}
}

// A restore into a new project holds its slot from submission; a new empty container cannot take it.
func TestCreateProjectWithinLimit_RespectsARunningRestoreHold(t *testing.T) {
	store, jobs := slotStore(t)
	ctx := context.Background()
	if err := jobs.StartRestoreJob(ctx, copyJob("a", "T1"), storage.ProjectSlot{OrgID: slotOrg, MaxProjects: 2}); err != nil {
		t.Fatalf("start the restore: %v", err)
	}
	err := createContainerWithinLimit(store, slotOrg, "late", 2)
	if !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("source database + running restore fill two slots; got %v", err)
	}
}

// A live database whose container exists but is already gone (deleted) still holds a slot.
func TestCountOrgProjects_LiveDatabaseOfADeletedContainerStillHoldsASlot(t *testing.T) {
	store := testStore(t)
	if err := store.Create(instanceRow("proj-live0001", "org-livedel")); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := store.seed().Exec(`UPDATE projects SET status = 'DELETED', deleted_at = now() WHERE org_id = 'org-livedel'`); err != nil {
		t.Fatalf("mark the container deleted: %v", err)
	}
	held, err := store.CountOrgProjects("org-livedel")
	if err != nil || held != 1 {
		t.Fatalf("held = %d (%v), want 1: an ACTIVE database must not be free because its container row says DELETED", held, err)
	}
}

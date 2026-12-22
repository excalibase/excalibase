package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1085: the refusals and store errors of the container removal and of the due sweep.

func TestContainerCallsWithoutAContainerStoreAreRefusedNotPanics(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	ctx := context.Background()
	if _, err := svc.FindContainer(ctx, "prj-aaaaaaaaaaaa"); !errors.Is(err, ErrContainerStoreMissing) {
		t.Fatalf("FindContainer = %v, want ErrContainerStoreMissing", err)
	}
	if err := svc.RemoveEmptyContainer(ctx, "prj-aaaaaaaaaaaa", storage.KeepBackups); !errors.Is(err, ErrContainerStoreMissing) {
		t.Fatalf("RemoveEmptyContainer = %v, want ErrContainerStoreMissing", err)
	}
	if held, err := svc.ContainerHoldCount(ctx, "prj-aaaaaaaaaaaa"); !errors.Is(err, ErrContainerStoreMissing) || held != 0 {
		t.Fatalf("ContainerHoldCount = %d, %v, want 0 and ErrContainerStoreMissing", held, err)
	}
}

func TestFindContainerAnswersTheContainerOrNotFound(t *testing.T) {
	rig := newContainerSweepRig(t)
	id := rig.addPending(t, rig.now)
	found, err := rig.svc.FindContainer(context.Background(), id)
	if err != nil || found.ID != id || found.OrgID != "org-1" {
		t.Fatalf("FindContainer = %+v, %v; want the container with its org", found, err)
	}
	if _, err := rig.svc.FindContainer(context.Background(), "prj-zzzzzzzzzzzz"); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("an unknown id = %v, want ErrContainerNotFound", err)
	}
}

// holdADatabase puts a database row on the container, as a project's own database does.
func (r *containerSweepRig) holdADatabase(t *testing.T, id string) {
	t.Helper()
	inst := &domain.DatabaseInstance{ProjectID: "db-" + id, OrgID: "org-1", Namespace: "ns-held"}
	if err := r.containers.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.InsertDatabase(context.Background(), inst, id)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveEmptyContainerRefusesAContainerThatHoldsAServiceAndLeavesIt(t *testing.T) {
	rig := newContainerSweepRig(t)
	id := rig.addPending(t, rig.now)
	rig.holdADatabase(t, id)
	if err := rig.svc.RemoveEmptyContainer(context.Background(), id, storage.KeepBackups); !errors.Is(err, storage.ErrContainerNotEmpty) {
		t.Fatalf("RemoveEmptyContainer = %v, want ErrContainerNotEmpty", err)
	}
	if !rig.exists(id) {
		t.Fatal("a refused removal deleted the container")
	}
	// The control: the same call on an empty container succeeds, so the refusal came from what it holds.
	empty := rig.addPending(t, rig.now)
	if err := rig.svc.RemoveEmptyContainer(context.Background(), empty, storage.KeepBackups); err != nil || rig.exists(empty) {
		t.Fatalf("an empty container: err=%v exists=%v, want removed", err, rig.exists(empty))
	}
}

func TestRemoveEmptyContainerOfAnUnknownIdIsNotFound(t *testing.T) {
	rig := newContainerSweepRig(t)
	if err := rig.svc.RemoveEmptyContainer(context.Background(), "prj-zzzzzzzzzzzz", storage.KeepBackups); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("RemoveEmptyContainer = %v, want ErrContainerNotFound", err)
	}
}

// brokenServices fails the count of what a container holds.
type brokenServices struct{ *fakestore.Projects }

func (brokenServices) ServicesOfProject(context.Context, string) ([]domain.ProjectService, error) {
	return nil, errors.New("store down")
}

func TestContainerHoldCountCountsWhatBlocksTheRemovalAndPassesOnAStoreError(t *testing.T) {
	rig := newContainerSweepRig(t)
	id := rig.addPending(t, rig.now)
	if held, err := rig.svc.ContainerHoldCount(context.Background(), id); err != nil || held != 0 {
		t.Fatalf("empty container: %d, %v, want 0", held, err)
	}
	rig.holdADatabase(t, id)
	if held, err := rig.svc.ContainerHoldCount(context.Background(), id); err != nil || held != 1 {
		t.Fatalf("one database: %d, %v, want 1", held, err)
	}
	rig.svc.SetContainerStore(brokenServices{rig.containers})
	if _, err := rig.svc.ContainerHoldCount(context.Background(), id); err == nil {
		t.Fatal("a store that cannot count answered as if it held nothing")
	}
}

// unlistableDue cannot list the due containers and counts the removals it is asked for.
type unlistableDue struct {
	*fakestore.Projects
	removals int
}

func (u *unlistableDue) DueNativeContainers(context.Context, time.Time) ([]string, error) {
	return nil, errors.New("list down")
}

func (u *unlistableDue) RemoveDueContainer(context.Context, string, time.Time, storage.BackupChoice) (bool, error) {
	u.removals++
	return true, nil
}

func TestDueSweepSurvivesAListFailureAndRemovesNothing(t *testing.T) {
	rig := newContainerSweepRig(t)
	id := rig.addPending(t, rig.now.Add(-time.Hour))
	store := &unlistableDue{Projects: rig.containers}
	rig.svc.SetContainerStore(store)
	report := rig.svc.RunDueDeletions(context.Background())
	if len(report.Deleted) != 0 || len(report.Failed) != 0 || store.removals != 0 || !rig.exists(id) {
		t.Fatalf("report = %+v, removals=%d; an unreadable list removes nothing and reports no failure", report, store.removals)
	}
}

// vanishedDue lists its ids but finds each already restored or gone when it removes it.
type vanishedDue struct{ *fakestore.Projects }

func (vanishedDue) RemoveDueContainer(context.Context, string, time.Time, storage.BackupChoice) (bool, error) {
	return false, nil
}

func TestDueSweepDoesNotCountAContainerThatVanishedBetweenListAndRemoval(t *testing.T) {
	rig := newContainerSweepRig(t)
	id := rig.addPending(t, rig.now.Add(-time.Hour))
	rig.svc.SetContainerStore(vanishedDue{rig.containers})
	report := rig.svc.RunDueDeletions(context.Background())
	if len(report.Deleted) != 0 || len(report.Failed) != 0 || !rig.exists(id) {
		t.Fatalf("report = %+v; a container that is not removed is neither deleted nor failed", report)
	}
}

// failsOne fails the removal of one id and removes the rest.
type failsOne struct {
	*fakestore.Projects
	bad string
}

func (f failsOne) RemoveDueContainer(ctx context.Context, id string, now time.Time, choice storage.BackupChoice) (bool, error) {
	if id == f.bad {
		return false, errors.New("boom")
	}
	return f.Projects.RemoveDueContainer(ctx, id, now, choice)
}

func TestDueSweepGoesOnAfterOneRemovalFails(t *testing.T) {
	rig := newContainerSweepRig(t)
	first := rig.addPending(t, rig.now.Add(-time.Hour))
	second := rig.addPending(t, rig.now.Add(-time.Hour))
	rig.svc.SetContainerStore(failsOne{Projects: rig.containers, bad: first})
	report := rig.svc.RunDueDeletions(context.Background())
	if len(report.Failed) != 1 || report.Failed[0] != first || len(report.Deleted) != 1 || report.Deleted[0] != second || rig.exists(second) || !rig.exists(first) {
		t.Fatalf("report = %+v; the failure is reported and the next container is still removed", report)
	}
}

// plainContainers is a container store that has no due-container sweep (embedding the interface hides it).
type plainContainers struct{ storage.ProjectWriteStore }

func TestDueSweepLeavesContainersAloneWhenTheStoreCannotSweepThem(t *testing.T) {
	rig := newContainerSweepRig(t)
	id := rig.addPending(t, rig.now.Add(-time.Hour))
	rig.svc.SetContainerStore(plainContainers{rig.containers})
	if report := rig.svc.RunDueDeletions(context.Background()); len(report.Deleted) != 0 || len(report.Failed) != 0 || !rig.exists(id) {
		t.Fatalf("report = %+v; a store with no due sweep leaves the container", report)
	}
}

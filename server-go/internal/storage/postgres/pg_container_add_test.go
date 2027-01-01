//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-943: the first database of a project made empty.

func addFirst(store *Store, container string, inst *domain.DatabaseInstance) error {
	return store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		_, err := w.InsertContainerDatabase(context.Background(), inst, container, false)
		return err
	})
}

func building(project, org string) *domain.DatabaseInstance {
	inst := instanceRow(project, org)
	inst.Status = domain.StatusProvisioning
	return inst
}

func TestAddDatabaseOverBudgetIsRefusedAndWritesNothing(t *testing.T) {
	store, org := budgetOrg(t, 400)
	container := seedContainer(t, store, org)
	if err := addFirst(store, container, building("proj-big", org)); !isRefusal(err) {
		t.Fatalf("a 0.5 vCPU database on 0.4 vCPU: %v, want a budget refusal", err)
	}
	if got, _ := store.FindByProjectID("proj-big"); got != nil {
		t.Fatal("a refused add left a row")
	}
	if found, err := store.FindProject(context.Background(), container); err != nil || found.Status != domain.ProjectActive {
		t.Fatalf("the project after a refused add: %+v %v", found, err)
	}
}

// Removing a failed add's database keeps the project and its reason, and gives the budget back.
func TestRemovingAFailedAddKeepsTheProjectAndFreesItsBudget(t *testing.T) {
	ctx := context.Background()
	store, org := budgetOrg(t, 500)
	container := seedContainer(t, store, org)
	if err := addFirst(store, container, building("proj-first", org)); err != nil {
		t.Fatal(err)
	}
	if err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		return w.RecordAddFailure(ctx, container, "the cluster refused it")
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("proj-first"); err != nil {
		t.Fatalf("remove the failed database: %v", err)
	}
	found, err := store.FindProject(ctx, container)
	if err != nil || !found.Native || found.Status != domain.ProjectActive || found.AddFailureReason != "the cluster refused it" || found.AddFailureAt == nil {
		t.Fatalf("the project: %+v %v, want it kept, native, with the reason", found, err)
	}
	if err := addFirst(store, container, building("proj-again", org)); err != nil {
		t.Fatalf("the whole budget should be free again: %v", err)
	}
}

// A container made for a legacy database is not native, and reads so.
func TestLegacyContainerIsNotNative(t *testing.T) {
	store := testStore(t)
	org := creditPerson(t, store, "lg")
	if err := store.Create(instanceRow("proj-legacy1", org)); err != nil {
		t.Fatal(err)
	}
	found, err := store.ProjectForDatabase(context.Background(), "proj-legacy1")
	if err != nil || found.Native {
		t.Fatalf("a legacy database's container: %+v %v, want not native", found, err)
	}
}

// An add and a delete of the same empty project race: one wins, and no row is left without its project.
func TestAddDatabaseRacesDeleteEmptyProject(t *testing.T) {
	ctx := context.Background()
	store, org := budgetOrg(t, 4000)
	for round := 0; round < 5; round++ {
		container := seedContainer(t, store, org)
		id := "proj-race" + string(rune('a'+round))
		results := race([]func() error{
			func() error { return addFirst(store, container, building(id, org)) },
			func() error {
				return store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
					return w.DeleteEmptyProject(ctx, container, storage.KeepBackups)
				})
			},
		})
		added, deleted := results[0] == nil, results[1] == nil
		if added == deleted {
			t.Fatalf("round %d: add %v, delete %v: exactly one must win", round, results[0], results[1])
		}
		row, _ := store.FindByProjectID(id)
		_, findErr := store.FindProject(ctx, container)
		switch {
		case added && (row == nil || findErr != nil || !errors.Is(results[1], storage.ErrContainerNotEmpty)):
			t.Fatalf("round %d: the add won but row %v, project %v, delete %v", round, row, findErr, results[1])
		case deleted && (row != nil || !errors.Is(findErr, storage.ErrContainerNotFound) || !errors.Is(results[0], storage.ErrContainerNotFound)):
			t.Fatalf("round %d: the delete won but row %v, project %v, add %v", round, row, findErr, results[0])
		}
	}
}

// Adds that may only be a project's first database, all at the same moment on an empty project: one goes in and
// every other is told the project already holds one, whatever the budget would still admit.
func TestFirstOnlyAddsAtOnceLetOneIn(t *testing.T) {
	ctx := context.Background()
	store, org := budgetOrg(t, 4000)
	container := seedContainer(t, store, org)
	steps := make([]func() error, 8)
	for i := range steps {
		id := "proj-first" + string(rune('a'+i))
		steps[i] = func() error { return addFirst(store, container, building(id, org)) }
	}
	added := 0
	for i, err := range race(steps) {
		switch {
		case err == nil:
			added++
		case !errors.Is(err, storage.ErrProjectHasDatabase):
			t.Fatalf("add %d: %v, want the project to hold a database already", i, err)
		}
	}
	if n, err := store.DatabasesInProject(ctx, container); err != nil || n != 1 || added != 1 {
		t.Fatalf("%d adds went in and the project holds %d databases (%v), want 1 and 1", added, n, err)
	}
}

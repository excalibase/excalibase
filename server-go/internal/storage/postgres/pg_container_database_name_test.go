//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1185: the insert settles the database name under the org lock, so two databases never share one.

func addBeside(store *Store, container string, inst *domain.DatabaseInstance) error {
	return store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		_, err := w.InsertContainerDatabase(context.Background(), inst, container, true)
		return err
	})
}

func shown(id, org, display string) *domain.DatabaseInstance {
	inst := building(id, org)
	inst.ProjectName, inst.DatabaseName = display, ""
	return inst
}

func TestADatabaseAddedBesideOthersIsNamedUnlikeAnyOfThem(t *testing.T) {
	store, org := budgetOrg(t, 4000)
	container := seedContainer(t, store, org)
	first := shown("proj-name-a", org, "shop")
	if err := addBeside(store, container, first); err != nil {
		t.Fatal(err)
	}
	if first.DatabaseName != "" {
		t.Fatalf("the first database was named %q, want the engine's default", first.DatabaseName)
	}
	// Two adds at once whose display names make one name.
	second, third := shown("proj-name-b", org, "order events"), shown("proj-name-c", org, "order-events")
	for _, err := range race([]func() error{
		func() error { return addBeside(store, container, second) },
		func() error { return addBeside(store, container, third) },
	}) {
		if err != nil {
			t.Fatal(err)
		}
	}
	a, b := second.DatabaseName, third.DatabaseName
	if a == b || (a != "order_events" && b != "order_events") || (a != "order_events_2" && b != "order_events_2") {
		t.Fatalf("names %q and %q, want order_events and order_events_2", a, b)
	}
	stored, err := store.FindByProjectID(second.ProjectID)
	if err != nil || stored.DatabaseName != a {
		t.Fatalf("stored name %+v (%v), want %q", stored, err, a)
	}
	taken := shown("proj-name-d", org, "ledger")
	taken.DatabaseName = a
	if err := addBeside(store, container, taken); !errors.Is(err, storage.ErrDatabaseNameTaken) {
		t.Fatalf("got %v, want ErrDatabaseNameTaken", err)
	}
}

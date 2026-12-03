//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-952: what a database reserves, and what the credit meter bills, follows the
// copies the database runs, never the plan's count. A plan that says 3 holds a
// database of 1 copy for 1; a plan that says 1 holds a database of 3 for 3.

func copiesOnPlan(t *testing.T, store *Store, plan int) {
	t.Helper()
	setTierRow(t, store, domain.Free, "500m", "512Mi", "5Gi", plan)
}

func withCopies(inst *domain.DatabaseInstance, copies int) *domain.DatabaseInstance {
	inst.Copies = &copies
	return inst
}

func TestCreateReservesTheRowsCopiesNotThePlans(t *testing.T) {
	for _, c := range []struct{ plan, copies int }{{3, 1}, {1, 3}} {
		store, org := budgetOrg(t, 100000)
		copiesOnPlan(t, store, c.plan)
		if err := store.Create(withCopies(instanceRow("proj-cp-create", org), c.copies)); err != nil {
			t.Fatalf("%+v: %v", c, err)
		}
		if _, held := reservedOf(t, store, "proj-cp-create"); held != int64(c.copies) {
			t.Errorf("plan %d, row %d: reserved %d copies", c.plan, c.copies, held)
		}
	}
}

func TestACreateWithoutCopiesFallsBackToThePlansCount(t *testing.T) {
	store, org := budgetOrg(t, 100000)
	copiesOnPlan(t, store, 3)
	if err := store.Create(instanceRow("proj-cp-nil", org)); err != nil {
		t.Fatal(err)
	}
	if _, held := reservedOf(t, store, "proj-cp-nil"); held != 3 {
		t.Errorf("a row with no copies reserved %d, want the plan's 3", held)
	}
}

func TestAddingADatabaseRecordsAndReservesItsCopies(t *testing.T) {
	store, org := budgetOrg(t, 100000)
	copiesOnPlan(t, store, 3)
	empty := instanceRow("proj-cp-add", org)
	empty.NoDatabase = true
	if err := store.Create(empty); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordDatabaseChoices(withCopies(instanceRow("proj-cp-add", org), 2), string(domain.StatusActive)); err != nil {
		t.Fatal(err)
	}
	if _, held := reservedOf(t, store, "proj-cp-add"); held != 2 {
		t.Errorf("reserved %d copies, want 2", held)
	}
	var recorded *int
	if err := store.db.QueryRow(`SELECT copies FROM database_instances WHERE project_id = 'proj-cp-add'`).Scan(&recorded); err != nil || recorded == nil || *recorded != 2 {
		t.Errorf("the row records copies %v (%v), want 2", recorded, err)
	}
}

func TestTheBackfillReservesTheRowsCopies(t *testing.T) {
	store := testStore(t)
	store.SetPlanBudget(gateOf(100000, 64*1024, 500, 5, true))
	org := orgOf(t, store, "cpbackfill")
	copiesOnPlan(t, store, 3)
	newDatabase(t, store, "proj-cp-back", org)
	if _, err := store.seed().Exec(`UPDATE database_instances SET copies = 1, reserved_copies = 0, reserved_cpu_milli = 0, reserved_memory_bytes = 0, reserved_disk_bytes = 0 WHERE project_id = 'proj-cp-back'`); err != nil {
		t.Fatal(err)
	}
	if n, failed, err := store.BackfillReservations(context.Background()); err != nil || n != 1 || len(failed) != 0 {
		t.Fatalf("%d %v %v", n, failed, err)
	}
	if _, held := reservedOf(t, store, "proj-cp-back"); held != 1 {
		t.Errorf("the backfill reserved %d copies for a 1-copy database, want 1", held)
	}
}

func TestTheCreditMeterBillsTheRowsCopiesWhenNothingIsRecorded(t *testing.T) {
	store := testStore(t)
	org := orgOf(t, store, "cpmeter")
	copiesOnPlan(t, store, 3)
	newDatabase(t, store, "proj-cp-meter", org)
	if _, err := store.seed().Exec(`UPDATE database_instances SET copies = 1 WHERE project_id = 'proj-cp-meter'`); err != nil {
		t.Fatal(err)
	}
	size, err := unrecordedDefault(context.Background(), store.db, "proj-cp-meter")
	if err != nil {
		t.Fatal(err)
	}
	one := size
	if _, err := store.seed().Exec(`UPDATE database_instances SET copies = 3 WHERE project_id = 'proj-cp-meter'`); err != nil {
		t.Fatal(err)
	}
	three, err := unrecordedDefault(context.Background(), store.db, "proj-cp-meter")
	if err != nil {
		t.Fatal(err)
	}
	if three.CPUMilli != 3*one.CPUMilli || one.CPUMilli != freeDatabaseCPU {
		t.Errorf("1 copy bills %d milli-CPU and 3 copies %d; want %d and three times it", one.CPUMilli, three.CPUMilli, freeDatabaseCPU)
	}
}

package postgres

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// A pause stops the bill for compute with the click, a resume and a create start it when the database runs, and a
// project waiting for its deletion costs nothing.
func TestTheBillEndsAtTheClickAndBeginsWhenItRuns(t *testing.T) {
	full := planbudget.Size{CPUMilli: 500, MemoryBytes: 1 << 30, DiskBytes: 1 << 30, Services: 1}
	diskOnly := planbudget.Size{DiskBytes: 1 << 30, Services: 1}
	nothing := planbudget.Size{}
	database := func(project, status string) planbudget.ServiceUse {
		return planbudget.ServiceUse{ProjectID: project, Kind: planbudget.KindDatabase, Status: status, Size: full, Full: &full}
	}
	of := func(project, kind string) planbudget.ServiceUse {
		return planbudget.ServiceUse{ProjectID: project, Kind: kind, Size: full}
	}
	deleted := database("deleted", "PENDING_DELETION")
	deleted.Waiting = true
	services := []planbudget.ServiceUse{
		database("runs", "ACTIVE"), database("pausing", "PAUSING"), of("pausing", planbudget.KindFunctions),
		database("resuming", "RESUMING"), database("creating", "PROVISIONING"), of("creating", planbudget.KindFunctions),
		deleted, of("deleted", planbudget.KindApp)}
	want := []planbudget.Size{full, diskOnly, full, diskOnly, nothing, nothing, nothing, nothing}

	got := stopBill(services)

	for i := range want {
		if got[i].Size != want[i] {
			t.Errorf("%s %s pays for %+v, want %+v", got[i].ProjectID, got[i].Kind, got[i].Size, want[i])
		}
		// A Full size is billed when the slot closes: a database that runs keeps it, one that pauses
		// too, in case the pause is given up.
		if wantFull := i <= 1; services[i].Full != nil && (got[i].Full != nil) != wantFull {
			t.Errorf("%s %s keeps Full=%v, want %v", got[i].ProjectID, got[i].Kind, got[i].Full != nil, wantFull)
		}
		if services[i].Size != full {
			t.Errorf("%s: the list handed in was changed", services[i].ProjectID)
		}
	}
	if empty := stopBill(nil); len(empty) != 0 {
		t.Errorf("an organization without services pays for %+v", empty)
	}
}

// A project whose apps run gets its first database: the row is PROVISIONING until the database runs.
func TestRunningAppsArePaidWhileADatabaseIsAdded(t *testing.T) {
	full := planbudget.Size{CPUMilli: 500, MemoryBytes: 1 << 30, DiskBytes: 1 << 30, Services: 1}
	got := stopBill([]planbudget.ServiceUse{
		{ProjectID: "p", Kind: planbudget.KindDatabase, Status: "PROVISIONING", Size: full},
		{ProjectID: "p", Kind: planbudget.KindApp, Size: full}})
	if got[1].Size != full {
		t.Errorf("the running app is billed %+v", got[1].Size)
	}
}

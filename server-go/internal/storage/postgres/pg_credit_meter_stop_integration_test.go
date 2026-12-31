//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

const sampledFunctionsCPU = 200

// sampledCompute takes one sample of the org and reads what its first slot bills.
func sampledCompute(t *testing.T, store *Store, org string) (cpu, disk int64) {
	t.Helper()
	if err := store.SampleOrg(context.Background(), org); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow(`SELECT cpu_milli, disk_bytes FROM usage_samples WHERE org_id = $1 ORDER BY slot_start LIMIT 1`, org).Scan(&cpu, &disk); err != nil {
		t.Fatal(err)
	}
	return cpu, disk
}

// billOf is what one status of a project is billed: the database's and its functions' CPU, its disk, and whether a
// running app beside them is still paid.
type billOf struct {
	status                    string
	database, functions, disk int64
	app                       bool
}

// What lands in usage_samples for each status, with functions and a running app in the same project. The room in the
// plan does not follow the bill, and another customer's running database is billed as before.
func TestTheSampleFollowsTheStatusAndTheRoomDoesNot(t *testing.T) {
	for _, want := range []billOf{
		{"ACTIVE", freeDatabaseCPU, sampledFunctionsCPU, freeDatabaseDisk, true},
		{"PAUSING", 0, sampledFunctionsCPU, freeDatabaseDisk, true},
		{"RESUMING", 0, sampledFunctionsCPU, freeDatabaseDisk, true},
		{"PROVISIONING", 0, 0, 0, true},
		{"PENDING_DELETION", 0, 0, 0, false},
	} {
		t.Run(want.status, func(t *testing.T) { assertBillOf(t, want) })
	}
}

func assertBillOf(t *testing.T, want billOf) {
	t.Helper()
	store, org, project, app := surgeOrg(t, "st")
	ctx := context.Background()
	fundOrg(t, store, org, "seed-st", credits.FromDollars(5), nil)
	other := creditPerson(t, store, "st2")
	fundOrg(t, store, other, "seed-st2", credits.FromDollars(5), nil)
	newDatabase(t, store, "proj-st2", other)
	mustExec(t, store, `UPDATE apps SET doc = '{"tier":"FREE","replicas":1,"status":"running"}' WHERE project_id = $1 AND id = $2`, project, app)
	mustExec(t, store, `UPDATE database_instances SET status = $2, has_functions_runtime = true WHERE project_id = $1`, project, want.status)
	room, err := planbudget.OrgUsage(ctx, store.db, org)
	if err != nil {
		t.Fatal(err)
	}

	cpu, disk := sampledCompute(t, store, org)

	var appCPU int64
	if want.app {
		appCPU = appShare(t, want.status, room)
	}
	if expected := want.database + want.functions + appCPU; cpu != expected {
		t.Errorf("%s bills %d CPU, want %d", want.status, cpu, expected)
	}
	if disk != want.disk {
		t.Errorf("%s bills %d disk, want %d", want.status, disk, want.disk)
	}
	if room.DiskBytes != freeDatabaseDisk {
		t.Errorf("the room changed with the bill: %+v", room)
	}
	if otherCPU, otherDisk := sampledCompute(t, store, other); otherCPU != freeDatabaseCPU || otherDisk != freeDatabaseDisk {
		t.Errorf("the other customer is billed %d CPU and %d disk", otherCPU, otherDisk)
	}
}

// appShare is the app's part of the room: what is left without the functions and, while it holds CPU, the database.
func appShare(t *testing.T, status string, room planbudget.Size) int64 {
	t.Helper()
	share := room.CPUMilli - sampledFunctionsCPU
	if status != "PENDING_DELETION" {
		share -= freeDatabaseCPU
	}
	if share <= 0 {
		t.Fatalf("the test's app holds no CPU: %+v", room)
	}
	return share
}

// The click comes in a slot the database has already run in: that slot stays paid in full.
func TestASlotTheDatabaseRanInStaysPaidAfterThePauseClick(t *testing.T) {
	store := testStore(t)
	org := creditPerson(t, store, "sk")
	fundOrg(t, store, org, "seed-sk", credits.FromDollars(5), nil)
	newDatabase(t, store, "proj-sk", org)
	if cpu, _ := sampledCompute(t, store, org); cpu != freeDatabaseCPU {
		t.Fatalf("a running database bills %d CPU", cpu)
	}

	mustExec(t, store, `UPDATE database_instances SET status = 'PAUSING' WHERE project_id = 'proj-sk'`)

	if cpu, _ := sampledCompute(t, store, org); cpu != freeDatabaseCPU {
		t.Errorf("the slot it ran in bills %d CPU after the click, want %d", cpu, freeDatabaseCPU)
	}
}

// A row that cannot be read is written anew and logged: the sample is not lost, so the slot is paid.
func TestAnUnreadableOpenSlotIsWrittenAnew(t *testing.T) {
	store := testStore(t)
	org := creditPerson(t, store, "ur")
	fundOrg(t, store, org, "seed-ur", credits.FromDollars(5), nil)
	newDatabase(t, store, "proj-ur", org)
	sampledCompute(t, store, org)
	mustExec(t, store, `UPDATE usage_samples SET cpu_milli = 0, breakdown = '{"not":"a list"}' WHERE org_id = $1`, org)

	if cpu, _ := sampledCompute(t, store, org); cpu != freeDatabaseCPU {
		t.Errorf("bills %d CPU, want %d", cpu, freeDatabaseCPU)
	}
}

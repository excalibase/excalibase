//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/creditmeter"
	"github.com/excalibase/provisioning-poc/internal/credits"
)

// testRates are the v1 rates, $12 / $6 / $0.12, used for databases and for containers alike so each test's
// figures stay round; the price split by kind has its own test.
var testRates = creditmeter.Rates{VCPUMonth: credits.FromDollars(12), RAMGiBMonth: credits.FromDollars(6), DiskGiBMonth: 120_000}

var (
	testPrices         = creditmeter.Prices{Version: "v1", Container: testRates, Database: testRates}
	repricedTestPrices = creditmeter.Prices{Version: "v2", Container: testRates, Database: creditmeter.Rates{VCPUMonth: credits.FromDollars(24), RAMGiBMonth: credits.FromDollars(6), DiskGiBMonth: 120_000}}
)

func TestASampleSplitsWhatContainersReserveFromWhatDatabasesReserve(t *testing.T) {
	store, org, project, app := surgeOrg(t, "kd")
	mustExec(t, store, `UPDATE apps SET doc = '{"tier":"FREE","replicas":2,"status":"running","disk":{"size":"3Gi"}}' WHERE project_id = $1 AND id = $2`, project, app)
	fundOrg(t, store, org, "seed-kd", credits.FromDollars(5), nil)
	ctx := context.Background()
	if err := store.SampleOrg(ctx, org); err != nil {
		t.Fatal(err)
	}
	var cpu, containerCPU, containerMemory, disk, containerDisk int64
	if err := store.db.QueryRow(`SELECT cpu_milli, container_cpu_milli, container_memory_bytes, disk_bytes, container_disk_bytes FROM usage_samples WHERE org_id = $1`, org).Scan(&cpu, &containerCPU, &containerMemory, &disk, &containerDisk); err != nil {
		t.Fatal(err)
	}
	if containerCPU <= 0 || containerMemory <= 0 || cpu-containerCPU != freeDatabaseCPU || containerDisk != 3<<30 || disk-containerDisk != freeDatabaseDisk {
		t.Fatalf("the app's share is the container column and the database's is the rest: total %d, container %d, memory %d, disk %d of %d", cpu, containerCPU, containerMemory, containerDisk, disk)
	}
	slots, err := store.UsageSlots(ctx, org, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil || len(slots) != 1 || slots[0].Container.CPUMilli != containerCPU || slots[0].Container.MemoryBytes != containerMemory {
		t.Fatalf("the container columns must come back with the slot: %+v %v", slots, err)
	}
}

func TestASlotKeepsTheLargestOfEachKindEvenFromDifferentSamples(t *testing.T) {
	store, org, project, app := surgeOrg(t, "kl")
	fundOrg(t, store, org, "seed-kl", credits.FromDollars(5), nil)
	ctx := context.Background()
	mustExec(t, store, `UPDATE apps SET doc = '{"tier":"FREE","replicas":1,"status":"running"}' WHERE project_id = $1 AND id = $2`, project, app)
	if err := store.SampleOrg(ctx, org); err != nil {
		t.Fatal(err)
	}
	// The database pauses and the app grows: the second sample has more containers and no database CPU.
	mustExec(t, store, `UPDATE database_instances SET status = 'PAUSED' WHERE project_id = $1`, project)
	mustExec(t, store, `UPDATE apps SET doc = '{"tier":"FREE","replicas":4,"status":"running"}' WHERE project_id = $1 AND id = $2`, project, app)
	if err := store.SampleOrg(ctx, org); err != nil {
		t.Fatal(err)
	}
	var databaseCPU, containerCPU int64
	if err := store.db.QueryRow(`SELECT database_cpu_milli, container_cpu_milli FROM usage_samples WHERE org_id = $1`, org).Scan(&databaseCPU, &containerCPU); err != nil {
		t.Fatal(err)
	}
	if databaseCPU != freeDatabaseCPU || containerCPU <= 0 {
		t.Fatalf("each kind keeps its own largest value: database %d (want %d), container %d", databaseCPU, freeDatabaseCPU, containerCPU)
	}
	slots, err := store.UsageSlots(ctx, org, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil || len(slots) != 1 || slots[0].Database.CPUMilli != freeDatabaseCPU {
		t.Fatalf("the database share must come back: %+v %v", slots, err)
	}
}

func TestASampleAnOlderBinaryWroteIsSplitFromItsBreakdown(t *testing.T) {
	store := testStore(t)
	org := creditPerson(t, store, "kb")
	slot := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	breakdown := `[{"kind":"database","size":{"cpuMilli":500,"memoryBytes":100,"diskBytes":7}},{"kind":"app","size":{"cpuMilli":250,"memoryBytes":50,"diskBytes":3}},{"kind":"functions","size":{"cpuMilli":200,"memoryBytes":10,"diskBytes":0}}]`
	if _, err := store.seed().Exec(`INSERT INTO usage_samples (org_id, slot_start, cpu_milli, memory_bytes, disk_bytes, breakdown) VALUES ($1, $2, 950, 160, 10, $3::jsonb)`, org, slot, breakdown); err != nil {
		t.Fatal(err)
	}
	slots, err := store.UsageSlots(context.Background(), org, slot, slot.Add(time.Hour))
	if err != nil || len(slots) != 1 {
		t.Fatalf("%v %v", slots, err)
	}
	if slots[0].Container != (creditmeter.Amounts{CPUMilli: 450, MemoryBytes: 60, DiskBytes: 3}) || slots[0].Database != (creditmeter.Amounts{CPUMilli: 500, MemoryBytes: 100, DiskBytes: 7}) {
		t.Fatalf("apps and functions are containers, the database is the rest: %+v", slots[0])
	}
}

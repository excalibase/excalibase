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

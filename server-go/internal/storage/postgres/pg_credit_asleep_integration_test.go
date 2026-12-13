//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/credits"
)

// A route's state changes are logged by the database itself, and a sample reads
// them: an asleep serverless database samples its disk only, the same database
// awake (or an always-on one) samples its full size.
func TestSampleOrg_ServerlessAsleepBillsDiskOnly(t *testing.T) {
	store := testStore(t)
	org := creditPerson(t, store, "sa")
	fundOrg(t, store, org, "seed-sa", credits.FromDollars(5), nil)
	newDatabase(t, store, "proj-sa-db", org)
	newDatabase(t, store, "proj-sa-always-on", org)
	ctx := context.Background()
	route := wakerRoute("proj-sa-db", "node-1", 30001)
	if err := store.PutWakerRoute(ctx, route); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkWakerRouteAsleep(ctx, "proj-sa-db"); err != nil {
		t.Fatal(err)
	}
	var logged int
	if err := store.seed().QueryRow(`SELECT count(*) FROM serverless_state_log WHERE project_id = 'proj-sa-db'`).Scan(&logged); err != nil || logged != 2 {
		t.Fatalf("logged %d state changes, %v", logged, err)
	}
	if err := store.SampleOrg(ctx, org); err != nil {
		t.Fatal(err)
	}
	rows := samplesOf(t, store, org)
	if len(rows) != 1 || rows[0].cpu <= freeDatabaseCPU || rows[0].cpu > freeDatabaseCPU+freeDatabaseCPU/5 || rows[0].disk != 2*freeDatabaseDisk {
		t.Fatalf("the always-on database in full and the sleeping one for its at most its one rounded-up minute (the slot may end first): %+v", rows)
	}
}

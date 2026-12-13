//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credits"
)

// The trigger on the routes table logs every state change.
func TestWakerRoutes_StateChangesAreLogged(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if err := store.PutWakerRoute(ctx, wakerRoute("proj-log-db", "node-1", 30001)); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkWakerRouteAsleep(ctx, "proj-log-db"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteWakerRoute(ctx, "proj-log-db"); err != nil {
		t.Fatal(err)
	}
	rows, err := store.seed().Query(`SELECT state FROM serverless_state_log WHERE project_id = 'proj-log-db' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			t.Fatal(err)
		}
		got = append(got, state)
	}
	if len(got) != 3 || got[0] != "sleeping" || got[1] != "asleep" || got[2] != "awake" {
		t.Fatalf("logged %v", got)
	}
}

// Asleep at the sample moment, awake from 10:01 to 10:04:30, asleep again: the slot is billed
// by the sample that comes after it closed, not by the one taken inside it.
func TestSampleOrg_ABriefWakeInsideASlotIsBilledOnceTheSlotClosed(t *testing.T) {
	store := testStore(t)
	org := creditPerson(t, store, "sa")
	fundOrg(t, store, org, "seed-sa", credits.FromDollars(5), nil)
	newDatabase(t, store, "proj-sa-db", org)
	newDatabase(t, store, "proj-sa-always-on", org)
	ctx := context.Background()
	var slot time.Time
	if err := store.seed().QueryRow(`SELECT date_bin('5 minutes', now(), TIMESTAMPTZ '2000-01-01')`).Scan(&slot); err != nil {
		t.Fatal(err)
	}
	closed := slot.Add(-meterSlot)
	for _, event := range []struct {
		state string
		at    time.Time
	}{{"asleep", closed.Add(-time.Hour)}, {"awake", closed.Add(time.Minute)}, {"asleep", closed.Add(4*time.Minute + 30*time.Second)}} {
		if _, err := store.seed().Exec(`INSERT INTO serverless_state_log (project_id, state, at) VALUES ('proj-sa-db', $1, $2)`, event.state, event.at); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SampleOrg(ctx, org); err != nil {
		t.Fatal(err)
	}
	// The sample taken inside the then-open slot: the sleeping database bills its disk only.
	if _, err := store.seed().Exec(`UPDATE usage_samples SET slot_start = $2 WHERE org_id = $1`, org, closed); err != nil {
		t.Fatal(err)
	}
	// Billing reads the per-tier shares, so the database share must match the total: only the always-on database.
	requireClosedSlotDatabaseCPU(t, store, org, closed, freeDatabaseCPU)
	rows := samplesOf(t, store, org)
	if len(rows) != 1 || rows[0].cpu != freeDatabaseCPU || rows[0].disk != 2*freeDatabaseDisk {
		t.Fatalf("the open slot: %+v", rows)
	}
	// The next sample, taken in the following slot, settles the closed one: 4 of its 5 minutes.
	if err := store.SampleOrg(ctx, org); err != nil {
		t.Fatal(err)
	}
	requireClosedSlotCPU(t, store, org, closed, freeDatabaseCPU+freeDatabaseCPU*4/5)
	requireClosedSlotDatabaseCPU(t, store, org, closed, freeDatabaseCPU+freeDatabaseCPU*4/5)
	// Settled once: a third sample adds nothing.
	if err := store.SampleOrg(ctx, org); err != nil {
		t.Fatal(err)
	}
	requireClosedSlotCPU(t, store, org, closed, freeDatabaseCPU+freeDatabaseCPU*4/5)
}

func requireClosedSlotCPU(t *testing.T, store *Store, org string, slot time.Time, want int64) {
	t.Helper()
	for _, row := range samplesOf(t, store, org) {
		if row.slot.Equal(slot) && row.cpu != want {
			t.Fatalf("the closed slot bills %d milli-CPU, want %d", row.cpu, want)
		}
	}
}

// requireClosedSlotDatabaseCPU checks the database share billing reads (EXC-998), not only the total.
func requireClosedSlotDatabaseCPU(t *testing.T, store *Store, org string, slot time.Time, want int64) {
	t.Helper()
	var got int64
	if err := store.seed().QueryRow(`SELECT database_cpu_milli FROM usage_samples WHERE org_id = $1 AND slot_start = $2`, org, slot).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("the slot's database share is %d milli-CPU, want %d", got, want)
	}
}

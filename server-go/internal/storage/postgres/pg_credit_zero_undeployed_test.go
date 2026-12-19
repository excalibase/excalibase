//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"
)

// Apps that were created and never deployed hold a reservation but run nothing. The database alone
// is inside the free allowance, so the pause must not take it to make room for them.
func TestAtZeroAnUndeployedAppsReservationDoesNotPauseTheDatabase(t *testing.T) {
	store, org := zeroStore(t, "zu")
	fund(t, store, org, 5)
	newDatabase(t, store, "proj-zu", org) // 500m, inside the 1000m allowance
	ageDatabase(t, store, "proj-zu", 30*24*time.Hour)
	for _, id := range []string{"app-a", "app-b", "app-c"} {
		addApp(t, store, "proj-zu", id, "PROVISIONING", 1, time.Hour) // 250m each
	}
	drain(t, store, org)

	work := &pauseApplying{store: store}
	enforcer := zeroEnforcer(store, work, zeroGate())
	ctx := context.Background()
	if err := enforcer.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.seed().Exec(`UPDATE credit_zero_orgs SET since = now() - interval '7 days 1 minute' WHERE org_id = $1`, org); err != nil {
		t.Fatal(err)
	}
	warnedLongAgo(t, store)
	if err := enforcer.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(work.calls) != 0 {
		t.Fatalf("what runs fits the allowance, yet credit paused: %v", work.calls)
	}
	held, err := NewCreditZeroStore(store).Holdings(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	if len(held.NotDeployed) != 3 || held.CPUMilli != 1250 {
		t.Fatalf("the budget still counts the three apps, and they are named apart: %+v", held)
	}
}

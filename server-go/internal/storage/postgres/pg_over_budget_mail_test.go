//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const overBudgetDay = 24 * time.Hour

func seedOverBudgetOrg(t *testing.T) (*OverBudgetMailStore, *Store, string) {
	t.Helper()
	store, userID := setupOrgTest(t)
	orgID := "org-over-budget"
	if err := store.CreateOrg(context.Background(), &domain.Org{ID: orgID, Name: orgID, Slug: orgID, Tier: domain.Standard, OwnerID: userID}); err != nil {
		t.Fatalf("seed org: %v", err)
	}
	return NewOverBudgetMailStore(store), store, orgID
}

func TestOverBudgetMailStoreGivesAnOrgOneClaimPerDay(t *testing.T) {
	throttle, store, orgID := seedOverBudgetOrg(t)
	ctx := context.Background()

	first, err := throttle.Claim(ctx, orgID, overBudgetDay)
	if err != nil || !first {
		t.Fatalf("first claim = %v, %v; want true", first, err)
	}
	// A second store over the same database is a restarted process: it must see the first claim.
	again, err := NewOverBudgetMailStore(store).Claim(ctx, orgID, overBudgetDay)
	if err != nil || again {
		t.Fatalf("claim after a restart = %v, %v; want false", again, err)
	}
	if _, err := store.db.Exec(`UPDATE over_budget_mail_log SET sent_at = now() - interval '25 hours' WHERE org_id = $1`, orgID); err != nil {
		t.Fatal(err)
	}
	next, err := throttle.Claim(ctx, orgID, overBudgetDay)
	if err != nil || !next {
		t.Fatalf("claim a day later = %v, %v; want true", next, err)
	}
}

func TestOverBudgetMailStoreReleaseGivesTheDayBack(t *testing.T) {
	throttle, _, orgID := seedOverBudgetOrg(t)
	ctx := context.Background()
	if ok, err := throttle.Claim(ctx, orgID, overBudgetDay); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := throttle.Release(ctx, orgID); err != nil {
		t.Fatal(err)
	}
	if ok, err := throttle.Claim(ctx, orgID, overBudgetDay); err != nil || !ok {
		t.Fatalf("claim after release = %v, %v; want true", ok, err)
	}
}

func TestOverBudgetMailStoreOnlyOneOfTwoRacingClaimsWins(t *testing.T) {
	throttle, _, orgID := seedOverBudgetOrg(t)
	results := make(chan bool, 2)
	for range 2 {
		go func() {
			ok, _ := throttle.Claim(context.Background(), orgID, overBudgetDay)
			results <- ok
		}()
	}
	wins := 0
	for range 2 {
		if <-results {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("%d claims won, want exactly 1", wins)
	}
}

func TestDeletingAnOrgDropsItsOverBudgetMailRow(t *testing.T) {
	throttle, store, orgID := seedOverBudgetOrg(t)
	if _, err := throttle.Claim(context.Background(), orgID, overBudgetDay); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`DELETE FROM orgs WHERE id = $1`, orgID); err != nil {
		t.Fatalf("delete org: %v", err)
	}
	var rows int
	if err := store.db.QueryRow(`SELECT count(*) FROM over_budget_mail_log`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rows left = %d, %v", rows, err)
	}
}

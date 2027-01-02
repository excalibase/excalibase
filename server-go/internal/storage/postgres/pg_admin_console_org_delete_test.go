//go:build integration

package postgres

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The pass deletes exactly what this list names.
func TestOrgDeletesOrderedNamesOnlyStandingOrdersOldestFirst(t *testing.T) {
	store, console := consoleFixture(t)
	ctx := context.Background()
	expect := func(when string, want ...string) {
		t.Helper()
		got, err := console.OrgDeletesOrdered(ctx)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: ordered = %v %v, want %v", when, got, err, want)
		}
	}
	suspend := func(user, org string, at time.Time) {
		t.Helper()
		if err := console.Suspend(ctx, adminconsole.Suspension{UserID: user, Email: user + "@example.test",
			Reason: "abuse", Code: adminconsole.ReasonOther, At: at, DeleteOrg: org}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CreateOrg(ctx, &domain.Org{ID: "o-empty", Name: "Empty", Slug: "empty", Tier: domain.Free, OwnerID: "u-cust"}); err != nil {
		t.Fatal(err)
	}
	first := time.Now().Add(-time.Hour)
	suspend("u-other", "", first)
	expect("a plain suspension")
	suspend("u-other", "o-other", first)
	suspend("u-cust", "o-empty", first.Add(time.Minute))
	expect("two orders", "o-other", "o-empty")
	if err := console.Unsuspend(ctx, "u-other"); err != nil {
		t.Fatal(err)
	}
	expect("the first owner released", "o-empty")
	if err := store.DeleteOrg(ctx, "o-empty"); err != nil {
		t.Fatal(err)
	}
	expect("the organisation is gone")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := console.OrgDeletesOrdered(cancelled); err == nil {
		t.Error("a list that cannot be read must say so, never that nothing is ordered")
	}
}

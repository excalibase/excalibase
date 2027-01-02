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

func TestOrgDeletesOpenNamesOnlyOrdersOlderThanTheTime(t *testing.T) {
	store, console := consoleFixture(t)
	ctx := context.Background()
	expect := func(when string, want ...string) {
		t.Helper()
		got, err := console.OrgDeletesOpen(ctx, time.Hour)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: open = %v %v, want %v", when, got, err, want)
		}
	}
	suspend := func(user, org string, ago time.Duration) {
		t.Helper()
		if err := console.Suspend(ctx, adminconsole.Suspension{UserID: user, Email: user + "@example.test",
			Reason: "abuse", Code: adminconsole.ReasonOther, At: time.Now().Add(-ago), DeleteOrg: org}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CreateOrg(ctx, &domain.Org{ID: "o-empty", Name: "Empty", Slug: "empty", Tier: domain.Free, OwnerID: "u-cust"}); err != nil {
		t.Fatal(err)
	}
	suspend("u-other", "", 3*time.Hour)
	expect("a plain suspension, long ago")
	suspend("u-cust", "o-empty", 50*time.Minute)
	expect("an order of 50 minutes ago")
	suspend("u-other", "o-other", 2*time.Hour)
	suspend("u-cust", "o-empty", 61*time.Minute)
	expect("two old orders", "o-other", "o-empty")
	if err := console.Unsuspend(ctx, "u-other"); err != nil {
		t.Fatal(err)
	}
	expect("the first owner was released", "o-empty")
	if err := store.DeleteOrg(ctx, "o-empty"); err != nil {
		t.Fatal(err)
	}
	expect("the organisation is gone")
}

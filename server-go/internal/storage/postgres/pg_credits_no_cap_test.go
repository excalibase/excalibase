//go:build integration

package postgres

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/credits"
)

// Every verified account gets the sign-up credit: how many already hold one decides nothing.
func TestAccountFortyOneGetsTheSignUpCredit(t *testing.T) {
	store := testStore(t)
	for n := 1; n <= 41; n++ {
		id := fmt.Sprintf("m%02d", n)
		creditPerson(t, store, id)
		if got := grant(t, store, id); got.Outcome != credits.OutcomeGranted {
			t.Fatalf("account %d: %+v", n, got)
		}
	}
}

// People the old cap left waiting hold a row in credit_waitlist. After the upgrade the sweeper finds
// them like anyone who has not been granted yet.
func TestPeopleLeftOnTheOldWaitlistAreStillPending(t *testing.T) {
	store := testStore(t)
	ctx := credgen.Unchecked(context.Background())
	creditPerson(t, store, "waited")
	if _, err := store.seed().Exec(`INSERT INTO credit_waitlist (user_id, queued_at) VALUES ('waited', now())`); err != nil {
		t.Fatal(err)
	}
	if state, err := store.CreditTrialState(ctx, "waited"); err != nil || state.State != "none" {
		t.Fatalf("state %+v %v", state, err)
	}
	pending, err := store.PendingCreditTrialUsers(ctx, creditsTerms, 10)
	if err != nil || !slices.Equal(pending, []string{"waited"}) {
		t.Fatalf("pending %v (%v)", pending, err)
	}
	if got := grant(t, store, "waited"); got.Outcome != credits.OutcomeGranted {
		t.Fatalf("%+v", got)
	}
}

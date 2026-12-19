//go:build integration

package postgres

import (
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// An empty account of an owner who never accepted the credit terms (a campaign or an admin entry waited on them)
// is not a credit that was used up: the refusal asks for the terms first.
func TestAnEmptyAccountOfAnOwnerWithoutTermsAsksForTheTermsNotForCredit(t *testing.T) {
	store, org := zeroStore(t, "zt")
	fund(t, store, org, 5)
	newDatabase(t, store, "proj-zt-a", org)
	newDatabase(t, store, "proj-zt-b", org)
	drain(t, store, org)
	if _, err := store.seed().Exec(`DELETE FROM credit_terms_acceptances WHERE user_id = 'zt'`); err != nil {
		t.Fatal(err)
	}

	err := store.Create(instanceRow("proj-zt-c", org))
	var refusal *planbudget.Refusal
	if !errors.As(err, &refusal) || !refusal.NeedsTerms || refusal.CreditExhausted || !strings.Contains(err.Error(), "accept the credit terms") {
		t.Fatalf("an owner without the terms is asked to accept them: %v", err)
	}
}

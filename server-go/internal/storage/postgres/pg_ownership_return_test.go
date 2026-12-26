package postgres

import (
	"slices"
	"testing"
)

// The undo takes each organization's locks in id order, as every membership write does, so the account
// added for a returned organization must sort in among the members the undo removes.
func TestWithReturnedOwner_KeepsOrganizationOrder(t *testing.T) {
	added := []addedMember{{orgID: "org-b", userID: "helper"}, {orgID: "org-d", userID: "helper"}}

	people := withReturnedOwner(added, []handedOverOrg{{id: "org-a"}, {id: "org-c"}}, "account")

	var orgs []string
	for _, person := range people {
		orgs = append(orgs, person.orgID)
	}
	if want := []string{"org-a", "org-b", "org-c", "org-d"}; !slices.Equal(orgs, want) {
		t.Fatalf("locked in order %v, want %v", orgs, want)
	}
}

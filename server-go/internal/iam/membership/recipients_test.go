package membership

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type policyOwners struct {
	addresses []string
	err       error
	asked     int
}

func (p *policyOwners) PolicyOwnerAddresses(context.Context, string) ([]string, error) {
	p.asked++
	return p.addresses, p.err
}

type rowMembers []*domain.OrgMember

func (r rowMembers) ListOrgMembers(context.Context, string) ([]*domain.OrgMember, error) {
	return r, nil
}

var ownerRow = rowMembers{{UserID: "role-owner", Role: domain.OrgRoleOwner, Email: "row-owner@test.example"}}

// While the policies decide, the people an "owners" mail goes to are those holding the owner-level managed
// policy; an owner row with no such attachment is not told, and a policy-only owner is.
func TestOwnerRecipientsWhilePoliciesDecideAreThePolicyOwners(t *testing.T) {
	source := &policyOwners{addresses: []string{"policy-owner@test.example"}}
	got, err := OwnerRecipients(t.Context(), ownerRow, "o", &OwnerPolicy{Owners: source})
	if err != nil || len(got) != 1 || got[0] != "policy-owner@test.example" {
		t.Fatalf("%v %v, want only the policy owner", got, err)
	}
}

func TestOwnerRecipientsUnreadablePoliciesAreAnErrorNotAnEmptyList(t *testing.T) {
	source := &policyOwners{err: errors.New("platform database down")}
	if got, err := OwnerRecipients(t.Context(), ownerRow, "o", &OwnerPolicy{Owners: source}); err == nil || got != nil {
		t.Fatalf("%v %v, want the error", got, err)
	}
	if _, err := OwnerRecipients(t.Context(), ownerRow, "o", &OwnerPolicy{}); err == nil {
		t.Error("an enforcing policy with no source must refuse")
	}
}

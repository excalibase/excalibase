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

func enforcing(on bool) func(context.Context) bool { return func(context.Context) bool { return on } }

var ownerRow = rowMembers{{UserID: "role-owner", Role: domain.OrgRoleOwner, Email: "row-owner@test.example"}}

// While the policies decide, the people an "owners" mail goes to are those holding the owner-level managed
// policy; an owner row with no such attachment is not told, and a policy-only owner is.
func TestOwnerRecipientsWhilePoliciesDecideAreThePolicyOwners(t *testing.T) {
	source := &policyOwners{addresses: []string{"policy-owner@test.example"}}
	got, err := OwnerRecipients(t.Context(), ownerRow, "o", &OwnerPolicy{Enforcing: enforcing(true), Owners: source})
	if err != nil || len(got) != 1 || got[0] != "policy-owner@test.example" {
		t.Fatalf("%v %v, want only the policy owner", got, err)
	}
}

func TestOwnerRecipientsWithTheFlagOffAreTheOwnerRows(t *testing.T) {
	source := &policyOwners{addresses: []string{"policy-owner@test.example"}}
	got, err := OwnerRecipients(t.Context(), ownerRow, "o", &OwnerPolicy{Enforcing: enforcing(false), Owners: source})
	if err != nil || len(got) != 1 || got[0] != "row-owner@test.example" || source.asked != 0 {
		t.Fatalf("%v %v asked %d, want the row owner and no policy read", got, err, source.asked)
	}
	if got, _ = OwnerRecipients(t.Context(), ownerRow, "o", nil); len(got) != 1 || got[0] != "row-owner@test.example" {
		t.Errorf("no policy wired: %v", got)
	}
}

func TestOwnerRecipientsUnreadablePoliciesAreAnErrorNotAnEmptyList(t *testing.T) {
	source := &policyOwners{err: errors.New("platform database down")}
	if got, err := OwnerRecipients(t.Context(), ownerRow, "o", &OwnerPolicy{Enforcing: enforcing(true), Owners: source}); err == nil || got != nil {
		t.Fatalf("%v %v, want the error", got, err)
	}
	if _, err := OwnerRecipients(t.Context(), ownerRow, "o", &OwnerPolicy{Enforcing: enforcing(true)}); err == nil {
		t.Error("an enforcing policy with no source must refuse")
	}
}

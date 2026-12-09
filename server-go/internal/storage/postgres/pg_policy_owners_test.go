//go:build integration

package postgres

import (
	"context"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// policyOrg is an org with an owner row, an admin row, a developer row, a policy-only owner (an OwnerAccess
// attachment and no member row) and an owner row whose attachments were lost.
func policyOrg(t *testing.T) (*Store, string) {
	t.Helper()
	store, org := zeroStore(t, "po")
	member(t, store, org, "po-admin", domain.OrgRoleAdmin, true)
	member(t, store, org, "po-dev", domain.OrgRoleDeveloper, true)
	member(t, store, org, "po-lost", domain.OrgRoleOwner, true)
	execWithoutTriggers(t, store, `DELETE FROM iam_attachments WHERE org_id = $1 AND user_id = 'po-lost'`, org)
	creditPersonNoOrg(t, store, "po-only")
	mustExec(t, store, `INSERT INTO iam_attachments (org_id, user_id, managed_policy, scope, source) VALUES ($1, 'po-only', 'OwnerAccess', '*', 'iam')`, org)
	creditPersonNoOrg(t, store, "po-scoped")
	mustExec(t, store, `INSERT INTO iam_attachments (org_id, user_id, managed_policy, scope, source) VALUES ($1, 'po-scoped', 'OwnerAccess', 'project/prj-aaaaaaaaaaaa', 'iam')`, org)
	return store, org
}

func creditPersonNoOrg(t *testing.T, store *Store, id string) {
	t.Helper()
	if err := store.CreateUser(context.Background(), userNamed(id, id)); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkEmailVerified(context.Background(), id, creditsNow); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyOwnerAddressesAreTheHoldersOfOwnerAccessOrgWide(t *testing.T) {
	store, org := policyOrg(t)
	got, err := store.PolicyOwnerAddresses(context.Background(), org)
	want := []string{"po-only@x.example.com", "po@x.example.com"}
	if err != nil || !slices.Equal(sorted(got), want) {
		t.Fatalf("%v %v, want %v: the owner and the policy-only owner, not an admin, a developer, a project-scoped grant or an owner row that lost its attachment", got, err, want)
	}
}

func TestCreditAudienceWhilePoliciesDecideIsOwnerAndAdminAccessHolders(t *testing.T) {
	store, org := policyOrg(t)
	ctx := context.Background()
	notices := NewCreditNoticeStore(store).WithPolicyAudience(func(context.Context) bool { return true })

	audience, err := notices.Audience(ctx, org)
	want := []string{"po-admin@x.example.com", "po-only@x.example.com", "po@x.example.com"}
	if err != nil || !slices.Equal(sorted(audience.Recipients), want) {
		t.Fatalf("%v %v, want %v", audience.Recipients, err, want)
	}
	for address, wantCan := range map[string]bool{"po-only@x.example.com": true, "po-lost@x.example.com": false, "po-dev@x.example.com": false} {
		if can, err := notices.CanReceive(ctx, org, address); err != nil || can != wantCan {
			t.Errorf("CanReceive(%s) = %v %v, want %v", address, can, err, wantCan)
		}
	}

	rows, err := NewCreditNoticeStore(store).WithPolicyAudience(func(context.Context) bool { return false }).Audience(ctx, org)
	if err != nil || !slices.Contains(rows.Recipients, "po-lost@x.example.com") || slices.Contains(rows.Recipients, "po-only@x.example.com") {
		t.Fatalf("with the flag off the roles decide: %v %v", rows.Recipients, err)
	}
}

func TestPolicyOwnerAddressesSkipInactiveAndUnverifiedPeople(t *testing.T) {
	store, org := policyOrg(t)
	ctx := context.Background()
	creditPersonNoOrg(t, store, "po-off")
	if err := store.CreateUser(ctx, userNamed("po-unverified", "po-unverified")); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"po-off", "po-unverified"} {
		mustExec(t, store, `INSERT INTO iam_attachments (org_id, user_id, managed_policy, scope, source) VALUES ($1, $2, 'OwnerAccess', '*', 'iam')`, org, id)
	}
	mustExec(t, store, `UPDATE users SET active = false WHERE id = 'po-off'`)

	got, err := store.PolicyOwnerAddresses(ctx, org)
	want := []string{"po-only@x.example.com", "po@x.example.com"}
	if err != nil || !slices.Equal(sorted(got), want) {
		t.Fatalf("%v %v, want %v: an inactive or unverified owner gets no mail, as the credit audience", got, err, want)
	}
}

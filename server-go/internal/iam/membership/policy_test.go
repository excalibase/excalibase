package membership

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakepolicy"
)

// While the policies decide, a person is in the org when they hold an attachment there, whatever the member
// rows say, and what they hold is what the policies allow.
func TestOfWhilePoliciesDecideIsTheAttachments(t *testing.T) {
	checker := fakepolicy.Checker{
		"policy-only": fakepolicy.Allow(authz.OrgUpdate),
		"role-only":   fakepolicy.Outsider(),
		"unreadable":  fakepolicy.Unreadable(),
	}
	ctx := checker.On(t.Context())

	member, err := Of(ctx, answer{}, "o", "policy-only")
	if err != nil || member == nil || !member.Holds(authz.OrgUpdate) || member.Holds(authz.OrgDelete) {
		t.Fatalf("a person with a policy and no member row: %+v %v", member, err)
	}
	if member.Role != policyctx.RoleCustom {
		t.Errorf("role %q, want it shown from the policy", member.Role)
	}
	if member.AtLeast(domain.OrgRoleViewer) || member.IsOwner() {
		t.Error("a role was asked while the policies decide")
	}

	owner := answer{row: &domain.OrgMember{Role: domain.OrgRoleOwner}}
	if member, err = Of(ctx, owner, "o", "role-only"); member != nil || err != nil {
		t.Fatalf("an owner row with no attachment is not a member: %+v %v", member, err)
	}
	if member, err = Of(ctx, owner, "o", "stranger"); member != nil || err != nil {
		t.Fatalf("a stranger: %+v %v", member, err)
	}
	if member, err = Of(ctx, owner, "o", "unreadable"); member != nil || !errors.Is(err, policyctx.ErrUnreadable) {
		t.Fatalf("an unreadable policy is an error, never a membership: %+v %v", member, err)
	}
}

// Without a checker the stored role decides, as before.
func TestOfWithNoCheckerIsTheStoredRole(t *testing.T) {
	member, err := Of(t.Context(), answer{row: &domain.OrgMember{Role: domain.OrgRoleViewer}}, "o", "u")
	if err != nil || member == nil || member.Holds(authz.OrgUpdate) || !member.Holds(authz.AppList) {
		t.Fatalf("viewer: %+v %v", member, err)
	}
}

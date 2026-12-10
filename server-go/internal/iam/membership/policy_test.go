package membership

import (
	"context"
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

// bothLists is a store that lists the orgs a person has a member row in and the orgs they hold an attachment in.
type bothLists struct{ rows, attached []*domain.Org }

func (b bothLists) FindOrgsByUser(context.Context, string) ([]*domain.Org, error) { return b.rows, nil }

func (b bothLists) FindOrgsByAttachment(context.Context, string) ([]*domain.Org, error) {
	return b.attached, nil
}

func orgIDs(orgs []*domain.Org) []string {
	ids := []string{}
	for _, org := range orgs {
		ids = append(ids, org.ID)
	}
	return ids
}

// While the policies decide, a person's orgs are those an attachment of theirs reaches: a policy-only person
// finds theirs, a member row alone finds nothing, and the role shown is the policy's.
func TestOrgsOfWhilePoliciesDecideAreTheOrgsAnAttachmentReaches(t *testing.T) {
	rowOrg := &domain.Org{ID: "org-row", Role: domain.OrgRoleOwner}
	attachedOrg := &domain.Org{ID: "org-policy"}
	store := bothLists{rows: []*domain.Org{rowOrg}, attached: []*domain.Org{attachedOrg}}
	checker := fakepolicy.Checker{"policy-only": fakepolicy.Allow(authz.OrgGet), "role-only": fakepolicy.Outsider()}

	orgs, err := OrgsOf(checker.On(t.Context()), store, "policy-only")
	if err != nil || len(orgs) != 2 || orgs[0].Role != policyctx.RoleCustom {
		t.Fatalf("a policy-only person: %v %v", orgIDs(orgs), err)
	}
	if orgs, err = OrgsOf(checker.On(t.Context()), store, "role-only"); err != nil || len(orgs) != 0 {
		t.Fatalf("a member row and no attachment must list nothing: %v %v", orgIDs(orgs), err)
	}
	if rowOrg.Role != domain.OrgRoleOwner {
		t.Error("the stored org was changed")
	}
	if orgs, _ = OrgsOf(t.Context(), store, "role-only"); len(orgs) != 1 || orgs[0].Role != domain.OrgRoleOwner {
		t.Errorf("without a checker the member rows list as before: %v", orgIDs(orgs))
	}
}

func TestOrgsOfListsAnOrgOnceWhenARowAndAnAttachmentBothReachIt(t *testing.T) {
	both := &domain.Org{ID: "org-both"}
	store := bothLists{rows: []*domain.Org{both}, attached: []*domain.Org{both}}
	ctx := fakepolicy.Checker{"u": fakepolicy.Allow(authz.OrgGet)}.On(t.Context())
	if orgs, err := OrgsOf(ctx, store, "u"); err != nil || len(orgs) != 1 {
		t.Fatalf("%v %v, want the org once", orgIDs(orgs), err)
	}
}

func TestOrgsOfUnreadablePoliciesAreAnErrorNeverAShorterList(t *testing.T) {
	store := bothLists{attached: []*domain.Org{{ID: "org-policy"}}}
	ctx := fakepolicy.Checker{"u": fakepolicy.Unreadable()}.On(t.Context())
	if orgs, err := OrgsOf(ctx, store, "u"); !errors.Is(err, policyctx.ErrUnreadable) || orgs != nil {
		t.Fatalf("%v %v, want ErrUnreadable", orgIDs(orgs), err)
	}
	if _, err := OrgsOf(ctx, orgsErr{errors.New("x")}, "u"); !errors.Is(err, policyctx.ErrUnreadable) {
		t.Errorf("a store that cannot list attachments must refuse, got %v", err)
	}
}

type failingLists struct {
	userErr, attachErr error
}

func (f failingLists) FindOrgsByUser(context.Context, string) ([]*domain.Org, error) {
	return nil, f.userErr
}

func (f failingLists) FindOrgsByAttachment(context.Context, string) ([]*domain.Org, error) {
	return nil, f.attachErr
}

// While the policies decide, a store that cannot list a person's orgs is unreadable, never a raw error a caller
// may turn into an empty list; with the flag off the store's own error comes back unchanged.
func TestOrgsOfWrapsStoreErrorsWhileEnforcing(t *testing.T) {
	down := errors.New("platform database down")
	enforcing := fakepolicy.Checker{}.On(t.Context())
	for name, src := range map[string]failingLists{"member rows": {userErr: down}, "attachments": {attachErr: down}} {
		if _, err := OrgsOf(enforcing, src, "u"); !errors.Is(err, policyctx.ErrUnreadable) {
			t.Errorf("%s: %v, want policyctx.ErrUnreadable", name, err)
		}
	}
	if _, err := OrgsOf(t.Context(), failingLists{userErr: down}, "u"); !errors.Is(err, down) || errors.Is(err, policyctx.ErrUnreadable) {
		t.Errorf("flag off: %v, want the store's own error", err)
	}
}

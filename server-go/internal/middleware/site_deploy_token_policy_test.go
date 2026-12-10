package middleware

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakepolicy"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func policyStanding(flags features.Flags, checker policyctx.Checker, orgs *fakestore.Orgs) DeployTokenStanding {
	_, users := gateFixtures()
	users.users[roleOnlyUser] = &domain.User{ID: roleOnlyUser, Role: "user", Active: true}
	users.users[policyOnlyUser] = &domain.User{ID: policyOnlyUser, Role: "user", Active: true}
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: gateProject, OrgID: testOrg})
	return DeployTokenStanding{Users: users, Instances: instances, Orgs: orgs, Policies: checker, Flags: flags}
}

// A build runs with no request: with the flag on, the connector is judged by the policies, so a
// person who holds the action only through a policy can deploy, and a role does not decide.
func TestDeployTokenStanding_PoliciesDecideWithNoRequest(t *testing.T) {
	orgs := fakestore.NewOrgs()
	orgs.AddMember(testOrg, roleOnlyUser, domain.OrgRoleDeveloper)
	checker := fakepolicy.Checker{policyOnlyUser: fakepolicy.Allow(authz.SiteDeploy), roleOnlyUser: fakepolicy.Allow(authz.AppDeploy)}
	standing := policyStanding(features.NewStatic(features.IAMEnforce), checker, orgs)

	policyOnly, err := standing.Standing(context.Background(), policyOnlyUser, gateProject)
	if err != nil || !policyOnly.CanDeploy {
		t.Fatalf("policy-only person: %+v, %v; want CanDeploy", policyOnly, err)
	}
	roleOnly, err := standing.Standing(context.Background(), roleOnlyUser, gateProject)
	if err != nil || roleOnly.CanDeploy {
		t.Fatalf("role-yes policy-no person: %+v, %v; want no deploy", roleOnly, err)
	}
	if !roleOnly.Held {
		t.Error("a policy no for a member must be Held, so nothing is deactivated or cancelled")
	}
}

// A person with no attachment at all lost the membership for good; that is not a hold.
func TestDeployTokenStanding_NoAttachmentIsNotHeld(t *testing.T) {
	standing := policyStanding(features.NewStatic(features.IAMEnforce), fakepolicy.Checker{}, fakestore.NewOrgs())
	got, err := standing.Standing(context.Background(), policyOnlyUser, gateProject)
	if err != nil || got.CanDeploy || got.Held {
		t.Fatalf("got %+v, %v; want a lost membership", got, err)
	}
}

// An unreadable policy is an error, never a yes or a no.
func TestDeployTokenStanding_UnreadablePolicyIsAnError(t *testing.T) {
	standing := policyStanding(features.NewStatic(features.IAMEnforce), fakepolicy.Checker{policyOnlyUser: fakepolicy.Unreadable(), gateCreator: fakepolicy.Unreadable()}, fakestore.NewOrgs())
	if _, err := standing.Standing(context.Background(), policyOnlyUser, gateProject); err == nil {
		t.Fatal("an unreadable policy answered a standing")
	}
	token := gateToken()
	if _, err := standing.CreatorCanDeploy(context.Background(), token); err == nil {
		t.Fatal("an unreadable policy answered the creator's standing")
	}
}

// The flag on with no gate wired is an error: the standing never falls back to a role.
func TestDeployTokenStanding_FlagOnWithoutGateIsAnError(t *testing.T) {
	orgs := fakestore.NewOrgs()
	orgs.AddMember(testOrg, roleOnlyUser, domain.OrgRoleOwner)
	standing := policyStanding(features.NewStatic(features.IAMEnforce), nil, orgs)
	_, err := standing.Standing(context.Background(), roleOnlyUser, gateProject)
	if err == nil || !errors.Is(err, policyctx.ErrUnreadable) {
		t.Fatalf("got %v, want the policies unreadable", err)
	}
}

// With the flag off the role still decides, and no hold is ever reported.
func TestDeployTokenStanding_FlagOffKeepsTheRole(t *testing.T) {
	orgs := fakestore.NewOrgs()
	orgs.AddMember(testOrg, roleOnlyUser, domain.OrgRoleViewer)
	standing := policyStanding(features.NewStatic(), fakepolicy.Checker{roleOnlyUser: fakepolicy.Allow(authz.SiteDeploy)}, orgs)
	got, err := standing.Standing(context.Background(), roleOnlyUser, gateProject)
	if err != nil || got.CanDeploy || got.Held {
		t.Fatalf("got %+v, %v; want the viewer role to refuse, no hold", got, err)
	}
}

func gateToken() *sites.DeployToken {
	tokens, _ := gateFixtures()
	return tokens.tokens[gateRawToken]
}

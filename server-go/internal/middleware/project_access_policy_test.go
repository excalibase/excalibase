package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

// policySpy is a checker that allows what its function says and records whom it was asked for.
type policySpy struct {
	allow    func(authz.Action) bool
	user     string
	project  string
	askedFor int
}

func (s *policySpy) ForProject(_ context.Context, userID, projectID string) func(authz.Action) bool {
	s.user, s.project = userID, projectID
	s.askedFor++
	return s.allow
}

func (s *policySpy) ForOrg(context.Context, string, string, string) func(authz.Action) bool {
	return s.allow
}

func allowAllExcept(denied ...authz.Action) func(authz.Action) bool {
	return func(action authz.Action) bool {
		for _, no := range denied {
			if action == no {
				return false
			}
		}
		return true
	}
}

// accessUnder resolves a member's access to the project under a request that carries the checker, through the gate
// the routes use.
func accessUnder(t *testing.T, role string, checker policyctx.Checker) *ProjectAccess {
	t.Helper()
	inst, orgs := storesWithMember("u1", role)
	request := projectRequest(http.MethodGet, testProject, memberUser("u1"), &domain.AccessToken{Scopes: auth.ScopeSession})
	if checker != nil {
		request = request.WithContext(policyctx.With(request.Context(), checker))
	}
	var access *ProjectAccess
	handler := RequireProjectAccess(inst, orgs)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		access = ProjectAccessFromContext(r.Context())
	}))
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if access == nil {
		t.Fatal("the member was not let in")
	}
	return access
}

func TestProjectAccess_MayFollowsThePolicyToo(t *testing.T) {
	cases := []struct {
		name    string
		role    string
		checker policyctx.Checker
		action  authz.Action
		want    bool
	}{
		{"no checker: the role decides", domain.OrgRoleAdmin, nil, authz.DatabaseGetCredentials, true},
		{"role and policy allow", domain.OrgRoleAdmin, &policySpy{allow: allowAllExcept()}, authz.DatabaseGetCredentials, true},
		{"the role allows and a deny refuses", domain.OrgRoleAdmin, &policySpy{allow: allowAllExcept(authz.DatabaseGetCredentials)}, authz.DatabaseGetCredentials, false},
		{"a deny on one action leaves another", domain.OrgRoleAdmin, &policySpy{allow: allowAllExcept(authz.DatabaseGetCredentials)}, authz.AppDeploy, true},
		{"the policy allows and the role does not", domain.OrgRoleViewer, &policySpy{allow: allowAllExcept()}, authz.AppDeploy, false},
		{"a policy that allows nothing", domain.OrgRoleOwner, &policySpy{allow: func(authz.Action) bool { return false }}, authz.AppList, false},
	}
	for _, c := range cases {
		access := accessUnder(t, c.role, c.checker)
		if got := access.May(c.action); got != c.want {
			t.Errorf("%s: May(%s) = %v, want %v", c.name, c.action, got, c.want)
		}
	}
}

func TestProjectAccess_MemberMayFollowsThePolicyToo(t *testing.T) {
	deny := &policySpy{allow: allowAllExcept(authz.DatabaseSetSSHTunnel)}
	if accessUnder(t, domain.OrgRoleAdmin, deny).MemberMay(authz.DatabaseSetSSHTunnel) {
		t.Error("a deny did not refuse MemberMay")
	}
	if !accessUnder(t, domain.OrgRoleAdmin, nil).MemberMay(authz.DatabaseSetSSHTunnel) {
		t.Error("with no checker the role did not decide MemberMay")
	}
}

func TestProjectAccess_TheCheckerIsAskedForTheCallerAndThePathProject(t *testing.T) {
	spy := &policySpy{allow: allowAllExcept()}
	accessUnder(t, domain.OrgRoleDeveloper, spy)
	if spy.user != "u1" || spy.project != testProject || spy.askedFor != 1 {
		t.Errorf("asked %d times for user %q project %q", spy.askedFor, spy.user, spy.project)
	}
}

// A rung is held when the role reaches it and the policies allow every action on it or below: one deny on the
// rung is a rung that is not held, which only ever hides a capability.
func TestProjectAccess_HoldsRung(t *testing.T) {
	adminRungDeny := &policySpy{allow: allowAllExcept(authz.DatabaseGetCredentials)}
	cases := []struct {
		name    string
		role    string
		checker policyctx.Checker
		rung    string
		want    bool
	}{
		{"no checker, admin holds admin", domain.OrgRoleAdmin, nil, domain.OrgRoleAdmin, true},
		{"role below the rung", domain.OrgRoleDeveloper, nil, domain.OrgRoleAdmin, false},
		{"all allowed", domain.OrgRoleAdmin, &policySpy{allow: allowAllExcept()}, domain.OrgRoleAdmin, true},
		{"a deny on an admin action", domain.OrgRoleAdmin, adminRungDeny, domain.OrgRoleAdmin, false},
		{"the same deny leaves the developer rung", domain.OrgRoleAdmin, adminRungDeny, domain.OrgRoleDeveloper, true},
		{"a policy that allows nothing", domain.OrgRoleOwner, &policySpy{allow: func(authz.Action) bool { return false }}, domain.OrgRoleDeveloper, false},
	}
	for _, c := range cases {
		if got := accessUnder(t, c.role, c.checker).HoldsRung(c.rung); got != c.want {
			t.Errorf("%s: HoldsRung(%s) = %v, want %v", c.name, c.rung, got, c.want)
		}
	}
}

// The gate on a route lets the caller in whatever the policies say about reading the project: the route's own
// action was decided by the gate in front of it. Only the lookups made outside a route (a token's binding, the
// alert list, the vault path, a deploy token's creator) treat a project the policies hide as not there.
func TestResolveProjectAccess_ProjectsThePoliciesHideAreNotThere(t *testing.T) {
	inst, orgs := storesWithMember("u1", domain.OrgRoleAdmin)
	hidden := &policySpy{allow: allowAllExcept(authz.ProjectGet)}
	ctx := policyctx.With(context.Background(), hidden)
	token := &domain.AccessToken{Scopes: auth.ScopeSession}
	if access := ResolveProjectAccess(ctx, memberUser("u1"), token, testProject, inst, orgs); access != nil {
		t.Error("a project whose reading the policies deny was resolved")
	}
	if access := ResolveProjectAccess(policyctx.With(context.Background(), &policySpy{allow: allowAllExcept()}), memberUser("u1"), token, testProject, inst, orgs); access == nil {
		t.Error("a project the policies allow was not resolved")
	}
	if access := ResolveProjectAccess(context.Background(), memberUser("u1"), token, testProject, inst, orgs); access == nil {
		t.Error("with no checker the project was not resolved")
	}
	if access := accessUnder(t, domain.OrgRoleAdmin, hidden); access == nil {
		t.Error("the route gate refused a project the policies hide; the route's own action is the gate's to decide")
	}
}

func TestProjectAccess_APlatformServiceCredentialIsNotJudgedByPolicies(t *testing.T) {
	access := &ProjectAccess{PlatformAdmin: true, policy: func(authz.Action) bool { return false }}
	if !access.May(authz.DatabaseGetCredentials) || !access.HoldsRung(domain.OrgRoleAdmin) || !access.PolicyAllows(authz.AppDeploy) {
		t.Error("a platform service credential was refused by a policy")
	}
	var none *ProjectAccess
	if none.PolicyAllows(authz.AppList) || none.HoldsRung(domain.OrgRoleViewer) {
		t.Error("an unresolved access was allowed")
	}
}

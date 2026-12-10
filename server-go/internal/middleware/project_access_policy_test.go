package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakepolicy"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const (
	policyOnlyUser = "policy-only"
	roleOnlyUser   = "role-only"
)

// chain is the project gates a route has: access, then a role rung.
func chain(inst *fakestore.Instances, orgs *fakestore.Orgs, minRole string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return RequireProjectAccess(inst, orgs)(RequireProjectRole(minRole, inst, orgs)(next))
	}
}

func policyRequest(user string, checker policyctx.Checker, decided bool) *http.Request {
	request := projectRequest(http.MethodGet, testProject, memberUser(user), nil)
	ctx := policyctx.With(request.Context(), checker)
	if decided {
		ctx = policyctx.MarkDecided(ctx)
	}
	return request.WithContext(ctx)
}

// With the policies deciding, a person who holds the action only through a policy gets in with no member
// row at all, and a person whose role says yes but whose policies say no does not.
func TestProjectGates_PoliciesDecideNotTheRole(t *testing.T) {
	inst, orgs := storesWithMember(roleOnlyUser, domain.OrgRoleOwner)
	checker := fakepolicy.Checker{
		policyOnlyUser: fakepolicy.Allow(authz.AppDeploy),
		roleOnlyUser:   fakepolicy.Outsider(),
	}
	cases := []struct {
		name string
		user string
		want int
	}{
		{"policy only, no member row", policyOnlyUser, http.StatusOK},
		{"owner role, no policy", roleOnlyUser, http.StatusNotFound},
		{"stranger", "stranger", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if code := serve(t, chain(inst, orgs, domain.OrgRoleAdmin), policyRequest(tc.user, checker, true)); code != tc.want {
				t.Errorf("got %d want %d", code, tc.want)
			}
		})
	}
}

// A role rung passes a request only when the gate has allowed it on the policies: a checker on the context
// with no decision is a refusal, never a pass.
func TestProjectGates_RoleRungNeedsTheGatesDecision(t *testing.T) {
	inst, orgs := storesWithMember(roleOnlyUser, domain.OrgRoleOwner)
	checker := fakepolicy.Checker{policyOnlyUser: fakepolicy.Allow(authz.AppDeploy, authz.ProjectGet)}
	if code := serve(t, chain(inst, orgs, domain.OrgRoleDeveloper), policyRequest(policyOnlyUser, checker, false)); code != http.StatusForbidden {
		t.Errorf("a request the gate did not allow passed the rung: %d, want 403", code)
	}
	if code := serve(t, chain(inst, orgs, domain.OrgRoleDeveloper), policyRequest(policyOnlyUser, checker, true)); code != http.StatusOK {
		t.Errorf("a request the gate allowed was refused by the rung: %d, want 200", code)
	}
}

// A rung that refuses a caller the policies hide the project from answers as for a project that is not there.
func TestProjectGates_ARungNeverConfirmsAProjectThePoliciesHide(t *testing.T) {
	inst, orgs := storesWithMember(roleOnlyUser, domain.OrgRoleOwner)
	checker := fakepolicy.Checker{policyOnlyUser: fakepolicy.Allow(authz.AppDeploy)}
	if code := serve(t, chain(inst, orgs, domain.OrgRoleDeveloper), policyRequest(policyOnlyUser, checker, false)); code != http.StatusNotFound {
		t.Errorf("a refused rung told a caller who cannot see the project %d, want 404", code)
	}
}

// Policies that cannot be read are a 503 at the project gate, never a 404 that says the project is not there.
func TestProjectGates_UnreadablePoliciesAre503(t *testing.T) {
	inst, orgs := storesWithMember(roleOnlyUser, domain.OrgRoleOwner)
	checker := fakepolicy.Checker{roleOnlyUser: fakepolicy.Unreadable()}
	if code := serve(t, chain(inst, orgs, domain.OrgRoleViewer), policyRequest(roleOnlyUser, checker, true)); code != http.StatusServiceUnavailable {
		t.Errorf("got %d, want 503", code)
	}
}

// With no checker on the context the gates answer from the role, as they always did.
func TestProjectGates_NoCheckerIsTheRole(t *testing.T) {
	inst, orgs := storesWithMember(roleOnlyUser, domain.OrgRoleDeveloper)
	for _, tc := range []struct {
		minRole string
		want    int
	}{{domain.OrgRoleDeveloper, http.StatusOK}, {domain.OrgRoleAdmin, http.StatusForbidden}} {
		request := projectRequest(http.MethodGet, testProject, memberUser(roleOnlyUser), nil)
		if code := serve(t, chain(inst, orgs, tc.minRole), request); code != tc.want {
			t.Errorf("%s rung: got %d want %d", tc.minRole, code, tc.want)
		}
	}
}

// A platform service principal and a service account keep their own answers while the policies decide.
func TestProjectGates_ServicePrincipalsAreUnchanged(t *testing.T) {
	inst, orgs := storesWithMember(roleOnlyUser, domain.OrgRoleOwner)
	operator := &domain.User{ID: "op", Role: testPlatformRole}
	token := &domain.AccessToken{Permissions: []string{"projects:info:read"}}
	request := projectRequest(http.MethodGet, testProject, operator, token)
	request = request.WithContext(policyctx.With(request.Context(), fakepolicy.Checker{}))
	if code := serve(t, chain(inst, orgs, domain.OrgRoleAdmin), request); code != http.StatusOK {
		t.Errorf("a platform service principal: %d, want 200", code)
	}
}

// What a person may do on a project is what their policies allow, whatever role their member row names.
func TestProjectAccess_MayAnswersFromThePolicies(t *testing.T) {
	inst, orgs := storesWithMember(roleOnlyUser, domain.OrgRoleOwner)
	checker := fakepolicy.Checker{
		policyOnlyUser: fakepolicy.Allow(authz.AppList, authz.DatabaseGetCredentials),
		roleOnlyUser:   fakepolicy.Allow(authz.AppList),
	}
	cases := []struct {
		user   string
		action authz.Action
		want   bool
	}{
		{policyOnlyUser, authz.DatabaseGetCredentials, true},
		{policyOnlyUser, authz.AppDeploy, false},
		{roleOnlyUser, authz.DatabaseGetCredentials, false},
		{roleOnlyUser, authz.AppList, true},
	}
	for _, tc := range cases {
		var got bool
		handler := RequireProjectAccess(inst, orgs)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = ProjectAccessFromContext(r.Context()).May(tc.action)
		}))
		handler.ServeHTTP(httptest.NewRecorder(), policyRequest(tc.user, checker, true))
		if got != tc.want {
			t.Errorf("%s May(%s) = %v, want %v", tc.user, tc.action, got, tc.want)
		}
	}
}

// The role a project shows for a person is the one their managed policy reproduces, never the stored one.
func TestProjectAccess_MemberRoleIsDisplayedFromThePolicy(t *testing.T) {
	inst, orgs := storesWithMember(roleOnlyUser, domain.OrgRoleOwner)
	standing := fakepolicy.Allow(authz.AppList)
	standing.RoleName = domain.OrgRoleViewer
	var role string
	handler := RequireProjectAccess(inst, orgs)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		role = ProjectAccessFromContext(r.Context()).MemberRole()
	}))
	handler.ServeHTTP(httptest.NewRecorder(), policyRequest(roleOnlyUser, fakepolicy.Checker{roleOnlyUser: standing}, true))
	if role != domain.OrgRoleViewer {
		t.Errorf("role %q, want the managed policy's %q", role, domain.OrgRoleViewer)
	}
}

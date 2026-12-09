package middleware

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const accountOrgID = testOrg

// permittedAccount is a request an account's decision allowed for the project the permit names.
func permittedAccount(r *http.Request, permit auth.ServiceAccountPermit) *http.Request {
	ctx := auth.WithServiceAccountPrincipal(r.Context(), auth.ServiceAccountIdentity{AccountID: "sa-1", OrgID: accountOrgID})
	return r.WithContext(auth.WithServiceAccountPermit(ctx, permit))
}

func ownPermit(target string) auth.ServiceAccountPermit {
	return auth.ServiceAccountPermit{AccountID: "sa-1", OrgID: accountOrgID, TargetID: target, Action: "app:Deploy"}
}

func accountFixture() (*fakestore.Instances, *fakestore.Orgs) {
	inst, orgs := storesWithMember("someone", domain.OrgRoleOwner)
	inst.Create(&domain.DatabaseInstance{ProjectID: testOtherProject, OrgID: testOtherOrg})
	return inst, orgs
}

func TestProjectAccessOfAnAccountNeedsThePermitOfThatProject(t *testing.T) {
	inst, orgs := accountFixture()
	cases := []struct {
		name    string
		project string
		permit  *auth.ServiceAccountPermit
		want    int
	}{
		{"its own project", testProject, permitPtr(ownPermit(testProject)), http.StatusOK},
		{"no permit", testProject, nil, http.StatusUnauthorized},
		{"a permit for another project", testProject, permitPtr(ownPermit(testOtherProject)), http.StatusNotFound},
		{"a project of another org under a permit for it", testOtherProject, permitPtr(ownPermit(testOtherProject)), http.StatusNotFound},
		{"a permit that names no project", testProject, permitPtr(ownPermit("")), http.StatusNotFound},
		{"an unknown project", "proj-zzz", permitPtr(ownPermit("proj-zzz")), http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := projectRequest(http.MethodGet, tc.project, nil, nil)
			if tc.permit != nil {
				r = permittedAccount(r, *tc.permit)
			} else {
				r = r.WithContext(auth.WithServiceAccountPrincipal(r.Context(), auth.ServiceAccountIdentity{AccountID: "sa-1", OrgID: accountOrgID}))
			}
			if code := serve(t, RequireProjectAccess(inst, orgs), r); code != tc.want {
				t.Errorf("got %d want %d", code, tc.want)
			}
		})
	}
}

func permitPtr(permit auth.ServiceAccountPermit) *auth.ServiceAccountPermit { return &permit }

func TestAnAccountPassesEveryRoleGateOnlyThroughItsPermitAndHoldsNoRole(t *testing.T) {
	inst, orgs := accountFixture()
	for _, role := range []string{domain.OrgRoleViewer, domain.OrgRoleDeveloper, domain.OrgRoleAdmin, domain.OrgRoleOwner} {
		r := permittedAccount(projectRequest(http.MethodPost, testProject, nil, nil), ownPermit(testProject))
		if code := serve(t, RequireProjectRole(role, inst, orgs), r); code != http.StatusOK {
			t.Errorf("role gate %s with a permit: %d", role, code)
		}
		bare := projectRequest(http.MethodPost, testProject, nil, nil)
		bare = bare.WithContext(auth.WithServiceAccountPrincipal(bare.Context(), auth.ServiceAccountIdentity{AccountID: "sa-1", OrgID: accountOrgID}))
		if code := serve(t, RequireProjectRole(role, inst, orgs), bare); code == http.StatusOK {
			t.Errorf("role gate %s without a permit let an account in", role)
		}
	}
	access := &ProjectAccess{Account: true}
	if access.RoleAtLeast(domain.OrgRoleViewer) || access.May("app:Deploy") || access.MemberMay("app:Deploy") || access.MemberRole() != "" {
		t.Error("an account's access answers as if it held a role")
	}
}

func TestAnAccountWritesPassTheRoleGateForWritesToo(t *testing.T) {
	inst, orgs := accountFixture()
	r := permittedAccount(projectRequest(http.MethodPost, testProject, nil, nil), ownPermit(testProject))
	if code := serve(t, RequireProjectRoleForWrites(domain.OrgRoleDeveloper, inst, orgs), r); code != http.StatusOK {
		t.Errorf("a write with a permit: %d", code)
	}
	r = projectRequest(http.MethodPost, testProject, nil, nil)
	if code := serve(t, RequireProjectRoleForWrites(domain.OrgRoleDeveloper, inst, orgs), r); code == http.StatusOK {
		t.Error("a write with neither user nor permit passed")
	}
}

func TestProjectAccessLetsAnAccountWriteWithoutAScopeToken(t *testing.T) {
	inst, orgs := accountFixture()
	r := permittedAccount(projectRequest(http.MethodPost, testProject, nil, nil), ownPermit(testProject))
	if code := serve(t, RequireProjectAccess(inst, orgs), r); code != http.StatusOK {
		t.Errorf("a decided write by an account: %d", code)
	}
}

func TestAnAccountAccessHoldsNoRoleEvenBesideAMemberRowOrAnAdminFlag(t *testing.T) {
	for name, access := range map[string]*ProjectAccess{
		"a clashing owner row": {Account: true, Member: &domain.OrgMember{Role: domain.OrgRoleOwner}},
		"an admin flag":        {Account: true, PlatformAdmin: true},
	} {
		if access.RoleAtLeast(domain.OrgRoleViewer) {
			t.Errorf("%s gave an account a role", name)
		}
	}
}

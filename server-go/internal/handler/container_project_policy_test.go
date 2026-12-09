package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakepolicy"
)

// doUnder is f.do with the policies deciding for the caller, as the enforcing gate leaves a request.
func (f *containerFixture) doUnder(standing fakepolicy.Standing, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	ctx := fakepolicy.Checker{containerUser: standing}.On(req.Context())
	req = req.WithContext(auth.SetUser(ctx, &domain.User{ID: containerUser, Role: "user"}))
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

// A caller who holds ProjectCreate only through a policy creates a project with no member row at all; an owner row
// with no policy that allows it does not; an unreadable policy is a 503.
func TestCreateProjectIsDecidedByThePolicies(t *testing.T) {
	cases := []struct {
		name     string
		role     string
		standing fakepolicy.Standing
		want     int
	}{
		{"policy only, no row", "", fakepolicy.Allow(authz.ProjectCreate), http.StatusCreated},
		{"owner row, policy says no", domain.OrgRoleOwner, fakepolicy.Allow(authz.AppList), http.StatusForbidden},
		{"owner row, no attachment", domain.OrgRoleOwner, fakepolicy.Outsider(), http.StatusForbidden},
		{"unreadable policies", domain.OrgRoleOwner, fakepolicy.Unreadable(), http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerFixture(t, domain.OrgRoleViewer, 5)
			f.orgs.RemoveOrgMember(t.Context(), storage.MemberChange{OrgID: containerOrg, UserID: containerUser})
			if tc.role != "" {
				f.orgs.AddMember(containerOrg, containerUser, tc.role)
			}
			if w := f.doUnder(tc.standing, http.MethodPost, "/api/projects", containerCreate); w.Code != tc.want {
				t.Errorf("%d %s, want %d", w.Code, w.Body, tc.want)
			}
		})
	}
}

// A project container read answers from the person's policies on that project, whatever role their row names.
func TestContainerReadIsDecidedByThePolicies(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleOwner, 5)
	id := f.create(t)
	path := "/api/projects/" + id + "/services"
	cases := []struct {
		name     string
		standing fakepolicy.Standing
		want     int
	}{
		{"policy allows", fakepolicy.Allow(authz.ProjectGet), http.StatusOK},
		{"policies hide the project", fakepolicy.Allow(authz.AppList), http.StatusNotFound},
		{"owner row, no attachment", fakepolicy.Outsider(), http.StatusNotFound},
	}
	for _, tc := range cases {
		if w := f.doUnder(tc.standing, http.MethodGet, path, ""); w.Code != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.name, w.Code, w.Body, tc.want)
		}
	}
}

// A caller the policies hide the project from is answered exactly as for a project that is not there, on a write
// too; one who can see it and may not delete it keeps the 403.
func TestContainerRefusalNeverConfirmsAHiddenProject(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleOwner, 5)
	id := f.create(t)
	absent := f.doUnder(fakepolicy.Allow(authz.ProjectDelete), http.MethodDelete, "/api/projects/prj-zzzzzzzzzzzz", "")
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		path := "/api/projects/" + id + "/services"
		if method == http.MethodDelete {
			path = "/api/projects/" + id
		}
		hiddenFrom := f.doUnder(fakepolicy.Allow(authz.AppList), method, path, "")
		if hiddenFrom.Code != http.StatusNotFound || hiddenFrom.Body.String() != absent.Body.String() {
			t.Errorf("%s hidden: %d %q, want %d %q", method, hiddenFrom.Code, hiddenFrom.Body, absent.Code, absent.Body)
		}
	}
	if w := f.doUnder(fakepolicy.Allow(authz.ProjectGet), http.MethodDelete, "/api/projects/"+id, ""); w.Code != http.StatusForbidden {
		t.Errorf("a caller who sees the project: %d %s, want 403", w.Code, w.Body)
	}
}

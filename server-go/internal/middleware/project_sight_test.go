package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakepolicy"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// A project of apps only has no database to read: project:Get shows its name. Deleting it now is asked of
// database:Delete, the right DELETE /api/provision/{id} checks.
func TestProjectSightOfAProjectWithoutADatabase(t *testing.T) {
	const projectID, user = "proj-apps", "u-member"
	instances, orgs := fakestore.NewInstances(), fakestore.NewOrgs()
	orgs.AddOrg("org-1", domain.Free)
	orgs.AddMember("org-1", user, domain.OrgRoleDeveloper)
	if err := instances.Create(&domain.DatabaseInstance{ProjectID: projectID, OrgID: "org-1", ProjectName: "tools", NoDatabase: true}); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		allowed     []authz.Action
		see, remove bool
	}{
		"project:Get":                     {[]authz.Action{authz.ProjectGet}, true, false},
		"project:Delete is not Get":       {[]authz.Action{authz.ProjectDelete}, false, false},
		"project:Delete beside Get":       {[]authz.Action{authz.ProjectGet, authz.ProjectDelete}, true, false},
		"database:Delete, the route's":    {[]authz.Action{authz.ProjectGet, authz.DatabaseDelete}, true, true},
		"database:Get shows no more here": {[]authz.Action{authz.DatabaseGet}, false, false},
	} {
		var see, remove bool
		handler := middleware.ProjectSight(instances, orgs)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			see, remove = middleware.MaySee(w)(projectID, true)
		}))
		ctx := policyctx.With(auth.SetUser(t.Context(), &domain.User{ID: user}), fakepolicy.Checker{user: fakepolicy.Allow(tc.allowed...)})

		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil))

		if see != tc.see || remove != tc.remove {
			t.Errorf("%s: see %v remove %v, want %v %v", name, see, remove, tc.see, tc.remove)
		}
	}
}

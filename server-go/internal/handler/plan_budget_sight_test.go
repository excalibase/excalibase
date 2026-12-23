package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakepolicy"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// The refusal that names a project waiting for deletion names it only to a caller who may see that
// project; everyone else reads "a deleted project" and its size (EXC-1059).
func TestADiskRefusalNamesAProjectOnlyToACallerWhoMaySeeIt(t *testing.T) {
	const projectID, member = "proj-old", "u-member"
	instances, orgs := fakestore.NewInstances(), fakestore.NewOrgs()
	orgs.AddOrg("org-1", domain.Free)
	orgs.AddMember("org-1", member, domain.OrgRoleDeveloper)
	orgs.AddMember("org-1", "u-hidden", domain.OrgRoleDeveloper)
	orgs.AddMember("org-1", "u-admin", domain.OrgRoleAdmin)
	if err := instances.Create(&domain.DatabaseInstance{ProjectID: projectID, OrgID: "org-1", ProjectName: "old-shop"}); err != nil {
		t.Fatal(err)
	}
	refusal := &planbudget.Refusal{Dimension: "disk", Waiting: []planbudget.Holding{{ProjectID: projectID, Name: "old-shop", DiskBytes: 3 << 30}}}
	refuse := custommw.ProjectSight(instances, orgs)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writePlanBudgetRefusal(w, refusal)
	}))

	for _, tc := range []struct {
		name, user, method string
		checker            policyctx.Checker
		named, removes     bool
	}{
		{"a developer", member, http.MethodPost, nil, true, false},
		{"an admin", "u-admin", http.MethodPost, nil, true, true},
		{"not a member of the org", "u-stranger", http.MethodPost, nil, false, false},
		{"a member the policies hide it from", "u-hidden", http.MethodPost, fakepolicy.Checker{"u-hidden": fakepolicy.Outsider()}, false, false},
		{"a member the policies let in without reading projects", "u-hidden", http.MethodPost, fakepolicy.Checker{"u-hidden": fakepolicy.Allow(authz.AppDeploy)}, false, false},
		{"a member the policies let see the project, not the database", "u-hidden", http.MethodPost, fakepolicy.Checker{"u-hidden": fakepolicy.Allow(authz.ProjectGet)}, false, false},
		{"a member the policies let see both", "u-hidden", http.MethodPost, fakepolicy.Checker{"u-hidden": fakepolicy.Allow(authz.ProjectGet, authz.DatabaseGet)}, true, false},
		{"a member the policies let delete it", "u-hidden", http.MethodPost, fakepolicy.Checker{"u-hidden": fakepolicy.Allow(authz.ProjectGet, authz.DatabaseGet, authz.DatabaseDelete)}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := auth.SetUser(t.Context(), &domain.User{ID: tc.user})
			if tc.checker != nil {
				ctx = policyctx.With(ctx, tc.checker)
			}
			answer := httptest.NewRecorder()
			refuse.ServeHTTP(answer, httptest.NewRequestWithContext(ctx, tc.method, "/", nil))
			assertDeletedProjectSentence(t, answer.Body.String(), tc.named, tc.removes)
		})
	}
}

// assertDeletedProjectSentence checks what a reader was told: the name only if named, how to free the space
// only if they may, and who can otherwise.
func assertDeletedProjectSentence(t *testing.T, body string, named, removes bool) {
	t.Helper()
	if got := strings.Contains(body, "old-shop"); got != named {
		t.Errorf("named = %v, want %v: %s", got, named, body)
	}
	if !named && !strings.Contains(body, "a deleted project is waiting for deletion and still holds 3 GiB") {
		t.Errorf("no size for the unnamed one: %s", body)
	}
	if got := strings.Contains(body, "which delete now frees"); got != removes {
		t.Errorf("told to delete = %v, want %v: %s", got, removes, body)
	}
	if !removes && !strings.Contains(body, "An admin of the organisation can delete it now") {
		t.Errorf("not told who can: %s", body)
	}
}

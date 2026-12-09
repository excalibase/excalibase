package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const accountTestID = "sa-1"

// permittedAccountRequest is a request a service account's decision allowed: the account and the permit it
// holds, and no user.
func permittedAccountRequest(method, path string, permit auth.ServiceAccountPermit) *http.Request {
	req := httptest.NewRequest(method, path, nil)
	ctx := auth.WithServiceAccountPrincipal(req.Context(), auth.ServiceAccountIdentity{AccountID: accountTestID, OrgID: containerOrg})
	return req.WithContext(auth.WithServiceAccountPermit(ctx, permit))
}

func TestActorIsNeverTakenForAUserWhenAnAccountActs(t *testing.T) {
	account := permittedAccountRequest(http.MethodPost, "/x", auth.ServiceAccountPermit{AccountID: accountTestID, OrgID: containerOrg})
	if got := actorID(account); got != "service-account:sa-1" {
		t.Errorf("actor of an account: %q", got)
	}
	if strings.HasPrefix(domain.ServiceAccountActor("x"), "usr") {
		t.Error("the actor of an account looks like a user id")
	}
	person := httptest.NewRequest(http.MethodPost, "/x", nil)
	person = person.WithContext(auth.SetUser(person.Context(), &domain.User{ID: "u-7"}))
	if got := actorID(person); got != "u-7" {
		t.Errorf("actor of a person: %q", got)
	}
	if got := actorID(httptest.NewRequest(http.MethodPost, "/x", nil)); got != "unknown" {
		t.Errorf("actor of nobody: %q", got)
	}
}

func TestMeOfAnAccountIsItsOwnIdentityAndOrg(t *testing.T) {
	rec := httptest.NewRecorder()
	(&AuthHandler{}).WhoAmI(rec, permittedAccountRequest(http.MethodGet, "/api/auth/me", auth.ServiceAccountPermit{AccountID: accountTestID, OrgID: containerOrg}))
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if body["kind"] != "service_account" || body["id"] != accountTestID || body["orgId"] != containerOrg || len(body) != 3 {
		t.Errorf("got %v", body)
	}
}

func TestMeOfAnAccountWithoutAPermitIsRefused(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req = req.WithContext(auth.WithServiceAccountPrincipal(req.Context(), auth.ServiceAccountIdentity{AccountID: accountTestID, OrgID: containerOrg}))
	rec := httptest.NewRecorder()
	(&AuthHandler{}).WhoAmI(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("%d", rec.Code)
	}
}

func servicesAs(f *containerFixture, id string, permit auth.ServiceAccountPermit) *httptest.ResponseRecorder {
	req := permittedAccountRequest(http.MethodGet, "/api/projects/"+id+"/services", permit)
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func TestServicesOfAProjectAnswerAnAccountOnlyThroughItsPermitOfThatProject(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleAdmin, 3)
	mine := f.createAs(t, "Shop")
	other := f.createAs(t, "Blog")
	permit := auth.ServiceAccountPermit{AccountID: accountTestID, OrgID: containerOrg, ProjectID: mine, TargetID: mine, Action: "project:Get"}

	if rec := servicesAs(f, mine, permit); rec.Code != http.StatusOK {
		t.Errorf("its project: %d %s", rec.Code, rec.Body)
	}
	if rec := servicesAs(f, other, permit); rec.Code != http.StatusNotFound {
		t.Errorf("another project of the org under this permit: %d", rec.Code)
	}
	otherOrg := permit
	otherOrg.OrgID = "org-2"
	if rec := servicesAs(f, mine, otherOrg); rec.Code != http.StatusNotFound {
		t.Errorf("a permit of another org: %d", rec.Code)
	}
	wrongAction := permit
	wrongAction.Action = "app:Deploy"
	if rec := servicesAs(f, mine, wrongAction); rec.Code != http.StatusNotFound {
		t.Errorf("a permit for another action: %d", rec.Code)
	}
	bare := httptest.NewRequest(http.MethodGet, "/api/projects/"+mine+"/services", nil)
	bare = bare.WithContext(auth.WithServiceAccountPrincipal(bare.Context(), auth.ServiceAccountIdentity{AccountID: accountTestID, OrgID: containerOrg}))
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, bare)
	if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusNotFound {
		t.Errorf("an account with no permit: %d", rec.Code)
	}
}

func (f *containerFixture) createAs(t *testing.T, name string) string {
	t.Helper()
	body := `{"orgId":"` + containerOrg + `","name":"` + name + `"}`
	rec := f.do(http.MethodPost, "/api/projects", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", name, rec.Code, rec.Body)
	}
	var view ContainerProjectView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view.ID
}

var _ = context.Background

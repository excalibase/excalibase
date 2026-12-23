package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1140: the policy editor lists the actions a policy may name, read from the code's own catalogue.

func askActions(t *testing.T, role, as string) *httptest.ResponseRecorder {
	t.Helper()
	orgs := fakestore.NewOrgs()
	orgs.AddOrg("org-1", domain.Free)
	orgs.AddMember("org-1", "u-1", role)
	h := NewIAMHandler(nil, orgs, nil)
	r := chi.NewRouter()
	r.Route("/api/orgs/{orgId}", h.OrgRoutes)
	req := httptest.NewRequest(http.MethodGet, "/api/orgs/org-1/iam/actions", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(auth.SetUser(context.Background(), &domain.User{ID: as, Role: "user"})))
	return w
}

func TestActionCatalogueListsEveryGrantableAction(t *testing.T) {
	w := askActions(t, domain.OrgRoleAdmin, "u-1")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var body struct {
		Actions []string `json:"actions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, action := range authz.All() {
		if action.Service() != authz.ServicePlatform {
			want = append(want, string(action))
		}
	}
	slices.Sort(want)
	if !slices.Equal(body.Actions, want) {
		t.Fatalf("got %d actions, want the %d grantable ones, sorted", len(body.Actions), len(want))
	}
}

func TestActionCatalogueNeedsTheRightToListPolicies(t *testing.T) {
	if w := askActions(t, domain.OrgRoleDeveloper, "u-1"); w.Code != http.StatusForbidden {
		t.Errorf("developer: %d", w.Code)
	}
	if w := askActions(t, domain.OrgRoleAdmin, "someone-else"); w.Code != http.StatusNotFound {
		t.Errorf("outsider: %d", w.Code)
	}
}

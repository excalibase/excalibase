package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-981: a key with a policy of org A lists org A only, though its owner is in A and B.
func TestListMyOrgs_AKeyWithAPolicySeesOnlyItsOwnOrg(t *testing.T) {
	orgA := &domain.Org{ID: "o-a", Slug: "a"}
	orgB := &domain.Org{ID: "o-b", Slug: "b"}
	h := NewOrgHandler(memberOrgs{member: []*domain.Org{orgA, orgB}}, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/orgs/", nil)
	ctx := auth.SetUser(req.Context(), &domain.User{ID: "owner", Role: "user", Active: true})
	ctx = auth.SetToken(ctx, &domain.AccessToken{KeyID: "AKEXAMPLE", PolicyRef: "pol-a", PolicyOrgID: orgA.ID})
	w := httptest.NewRecorder()
	h.ListMyOrgs(w, req.WithContext(ctx))

	var orgs []domain.Org
	if err := json.NewDecoder(w.Body).Decode(&orgs); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || len(orgs) != 1 || orgs[0].ID != orgA.ID {
		t.Fatalf("%d orgs = %+v, want only the key's org", w.Code, orgs)
	}
}

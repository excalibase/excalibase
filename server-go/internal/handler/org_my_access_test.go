package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type roleOrgStore struct {
	storage.OrgStore
	role string
}

func (s roleOrgStore) GetOrgMember(_ context.Context, orgID, userID string) (*domain.OrgMember, error) {
	if s.role == "" {
		return nil, nil
	}
	return &domain.OrgMember{OrgID: orgID, UserID: userID, Role: s.role}, nil
}

func myAccess(t *testing.T, role string) (int, map[string]bool) {
	t.Helper()
	h := NewOrgHandler(roleOrgStore{role: role}, nil)
	r := chi.NewRouter()
	r.Get("/orgs/{orgId}/my-access", h.MyAccess)
	req := httptest.NewRequest(http.MethodGet, "/orgs/org1/my-access", nil)
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "u1"}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var body struct {
		Actions map[string]bool `json:"actions"`
	}
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, body.Actions
}

func TestMyAccessAnswersWhatEachRoleMayDo(t *testing.T) {
	cases := map[string]map[authz.Action]bool{
		domain.OrgRoleOwner:     {authz.IAMInviteMember: true, authz.OrgUpdate: true, authz.OrgDelete: true, authz.ProjectDelete: true},
		domain.OrgRoleAdmin:     {authz.IAMInviteMember: true, authz.OrgUpdate: true, authz.OrgDelete: false, authz.ProjectDelete: true},
		domain.OrgRoleDeveloper: {authz.IAMInviteMember: false, authz.OrgUpdate: false, authz.OrgDelete: false, authz.ProjectDelete: false},
		domain.OrgRoleViewer:    {authz.IAMInviteMember: false, authz.OrgUpdate: false, authz.OrgDelete: false, authz.ProjectDelete: false},
	}
	for role, want := range cases {
		code, got := myAccess(t, role)
		if code != http.StatusOK {
			t.Fatalf("%s: got %d", role, code)
		}
		for action, allowed := range want {
			if got[string(action)] != allowed {
				t.Errorf("%s: %s = %v, want %v", role, action, got[string(action)], allowed)
			}
		}
	}
}

// Every action the answer names is the one the server's own check asks about, so the answer cannot drift from the refusal.
func TestMyAccessAgreesWithTheServersOwnCheck(t *testing.T) {
	for _, role := range []string{domain.OrgRoleOwner, domain.OrgRoleAdmin, domain.OrgRoleDeveloper, domain.OrgRoleViewer} {
		_, got := myAccess(t, role)
		if len(got) != len(myAccessActions) {
			t.Fatalf("%s: %d answers for %d actions", role, len(got), len(myAccessActions))
		}
		for _, action := range myAccessActions {
			_, may := mayInOrg(t.Context(), roleOrgStore{role: role}, "org1", "u1", action)
			if got[string(action)] != may {
				t.Errorf("%s: %s answered %v, the server's check says %v", role, action, got[string(action)], may)
			}
		}
	}
}

func TestMyAccessHidesAnOrgThePersonIsNotIn(t *testing.T) {
	if code, _ := myAccess(t, ""); code != http.StatusNotFound {
		t.Fatalf("a non-member got %d, want 404", code)
	}
}

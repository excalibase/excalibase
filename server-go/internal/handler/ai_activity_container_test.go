package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/go-chi/chi/v5"
)

const activityContainer = "prj-aaaaaaaaaaaa"

// asContainerMember serves a request as "me" on a project named by its container
// id, where the gate leaves a Container on the access and no Instance.
func asContainerMember(h *AIActivityHandler, target, role string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/ai-activity", h.Routes)
	req := httptest.NewRequest(http.MethodDelete, target, nil)
	ctx := auth.SetUser(req.Context(), &domain.User{ID: "me", Active: true})
	ctx = auth.SetToken(ctx, &domain.AccessToken{TokenHash: "session", Scopes: auth.ScopeSession})
	ctx = middleware.WithProjectAccess(ctx, &middleware.ProjectAccess{
		Container: &domain.Project{ID: activityContainer, OrgID: activityOrg},
		Member:    &domain.OrgMember{OrgID: activityOrg, UserID: "me", Role: role},
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(ctx))
	return w
}

func TestAIActivityRevokeOnAContainerIdReadsTheOrgFromTheContainer(t *testing.T) {
	store := newFakeRevokeStore()
	store.tokens["theirs"].ProjectID = activityContainer
	store.used[activityContainer+"/theirs"] = true
	w := asContainerMember(revokeHandler(store), "/api/projects/"+activityContainer+"/ai-activity/tokens/theirs", domain.OrgRoleOwner)
	if w.Code != http.StatusOK || store.tokens["theirs"] != nil {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

func TestAIActivityRevokeOnAContainerIdStillRefusesAnOutsiderToken(t *testing.T) {
	store := newFakeRevokeStore()
	store.tokens["outsider"].ProjectID = activityContainer
	store.used[activityContainer+"/outsider"] = true
	w := asContainerMember(revokeHandler(store), "/api/projects/"+activityContainer+"/ai-activity/tokens/outsider", domain.OrgRoleOwner)
	if w.Code != http.StatusForbidden || store.tokens["outsider"] == nil {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakepolicy"
)

// asPolicyMember serves a request as "me" whose policies are the checker's, the way the gates leave it.
func asPolicyMember(t *testing.T, h *AIActivityHandler, target string, checker fakepolicy.Checker) *httptest.ResponseRecorder {
	t.Helper()
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/ai-activity", h.Routes)
	req := httptest.NewRequest(http.MethodDelete, target, nil)
	ctx := checker.On(req.Context())
	ctx = auth.SetUser(ctx, &domain.User{ID: "me", Active: true})
	ctx = auth.SetToken(ctx, &domain.AccessToken{TokenHash: "session", Scopes: auth.ScopeSession})
	ctx = middleware.WithProjectAccess(ctx, &middleware.ProjectAccess{
		Instance: &domain.DatabaseInstance{ProjectID: "proj-a", OrgID: activityOrg},
		Standing: checker["me"],
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(ctx))
	return w
}

// While the policies decide, another member's token is revoked by someone whose own access covers everything the
// owner of the token may do, and by nobody else: no stored role is compared.
func TestAIActivityRevokeFollowsContainmentOfPolicies(t *testing.T) {
	revoker := fakepolicy.Allow(authz.ProjectRevokeMemberAiToken, authz.AppList, authz.AppDeploy, authz.DatabaseGetCredentials)
	cases := []struct {
		name, token string
		caller      fakepolicy.Standing
		target      fakepolicy.Standing
		want        int
	}{
		{"target holds less", "theirs", revoker, fakepolicy.Allow(authz.AppList), http.StatusOK},
		{"target holds the same", "theirs", revoker, revoker, http.StatusOK},
		{"target holds more", "admins", revoker, fakepolicy.Allow(authz.AppList, authz.DatabaseCreateServiceKey), http.StatusForbidden},
		{"target is no member", "outsider", revoker, fakepolicy.Outsider(), http.StatusForbidden},
		{"target unreadable", "theirs", revoker, fakepolicy.Unreadable(), http.StatusServiceUnavailable},
		{"caller may not revoke members' tokens", "theirs", fakepolicy.Allow(authz.AppList), fakepolicy.Allow(authz.AppList), http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeRevokeStore()
			owner := store.tokens[tc.token].UserID
			checker := fakepolicy.Checker{"me": tc.caller, owner: tc.target}
			w := asPolicyMember(t, revokeHandler(store), "/api/projects/proj-a/ai-activity/tokens/"+tc.token, checker)
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if _, kept := store.tokens[tc.token]; kept != (tc.want != http.StatusOK) {
				t.Fatalf("token kept %v after %d", kept, w.Code)
			}
		})
	}
}

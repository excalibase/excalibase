package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakepolicy"
)

// asPolicyMember serves a request as "me" whose policies are the checker's, the way the gates leave it.
func asPolicyMember(t *testing.T, h *AIActivityHandler, target string, checker fakepolicy.Checker) *httptest.ResponseRecorder {
	t.Helper()
	return asPolicyMemberOn(t, h, target, checker.On, checker["me"])
}

func asPolicyMemberOn(t *testing.T, h *AIActivityHandler, target string, on func(context.Context) context.Context, caller policyctx.Standing) *httptest.ResponseRecorder {
	t.Helper()
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/ai-activity", h.Routes)
	req := httptest.NewRequest(http.MethodDelete, target, nil)
	ctx := on(req.Context())
	ctx = auth.SetUser(ctx, &domain.User{ID: "me", Active: true})
	ctx = auth.SetToken(ctx, &domain.AccessToken{TokenHash: "session", Scopes: auth.ScopeSession})
	ctx = middleware.WithProjectAccess(ctx, &middleware.ProjectAccess{
		Instance: &domain.DatabaseInstance{ProjectID: "proj-a", OrgID: activityOrg},
		Standing: caller,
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

// A caller whose "*" is scoped to this project holds none of the org's rights, so an org admin's token, which
// carries them, is not theirs to revoke; the org rights are compared too, never dropped from the comparison.
func TestAIActivityRevokeComparesOrgRightsToo(t *testing.T) {
	everything := fakepolicy.Allow(authz.All()...)
	cases := []struct {
		name         string
		callerOrg    fakepolicy.Standing
		ownerOrg     fakepolicy.Standing
		ownerProject fakepolicy.Standing
		want         int
	}{
		{"project-wide caller, org admin's token", fakepolicy.Outsider(), everything, everything, http.StatusForbidden},
		{"both hold the org", everything, everything, everything, http.StatusOK},
		{"owner has no org rights", fakepolicy.Outsider(), fakepolicy.Outsider(), everything, http.StatusOK},
		{"owner's org rights unreadable", everything, fakepolicy.Unreadable(), everything, http.StatusServiceUnavailable},
		{"no database pinned, owner may hold databases", everything, everything, unpinnedDatabases(everything), http.StatusForbidden},
		{"a database id never pins creating a database", everything, everything, unpinnedCreate(everything), http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeRevokeStore()
			owner := store.tokens["theirs"].UserID
			checker := fakepolicy.Split{
				Projects: fakepolicy.Checker{"me": everything, owner: tc.ownerProject},
				Orgs:     fakepolicy.Checker{"me": tc.callerOrg, owner: tc.ownerOrg},
			}
			w := asPolicyMemberOn(t, revokeHandler(store), "/api/projects/proj-a/ai-activity/tokens/theirs", checker.On, everything)
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if _, kept := store.tokens["theirs"]; kept != (tc.want != http.StatusOK) {
				t.Fatalf("token kept %v after %d", kept, w.Code)
			}
		})
	}
}

// unpinnedDatabases is the standing of a project id that pins no database: the actions inside a database have no name.
func unpinnedDatabases(base fakepolicy.Standing) fakepolicy.Standing {
	base.Unpinned = map[authz.Action]bool{authz.DatabaseCreateServiceKey: true}
	return base
}

// unpinnedCreate is the standing of a database id: creating a database is about the container, so it has no name there.
func unpinnedCreate(base fakepolicy.Standing) fakepolicy.Standing {
	base.Unpinned = map[authz.Action]bool{authz.DatabaseCreate: true}
	return base
}

func TestAIActivityRevokeThroughAContainerIdAsksForADatabaseId(t *testing.T) {
	everything := fakepolicy.Allow(authz.All()...)
	const container = "prj-aaaaaaaaaaaa"
	store := newFakeRevokeStore()
	store.tokens["boxed"] = &domain.AccessToken{TokenHash: "boxed", TokenPrefix: "excali_bo", UserID: "teammate", Name: "c", ProjectID: container}
	store.used[container+"/boxed"] = true
	owner := store.tokens["boxed"].UserID
	checker := fakepolicy.Split{
		Projects: fakepolicy.Checker{"me": everything, owner: everything},
		Orgs:     fakepolicy.Checker{"me": everything, owner: everything},
	}
	w := asPolicyMemberOn(t, revokeHandler(store), "/api/projects/"+container+"/ai-activity/tokens/boxed", checker.On, everything)
	if w.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409: %s", w.Code, w.Body.String())
	}
	if _, kept := store.tokens["boxed"]; !kept {
		t.Fatal("the token was revoked")
	}
}

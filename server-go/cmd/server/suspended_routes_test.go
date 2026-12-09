package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
)

// EXC-845: a member of a suspended owner's org must not change anything on
// the project, whichever handler the route reaches. The gate is one middleware
// on every project mount; this walks the real router so a route mounted
// without it, or a new write that nobody decided about, fails here.

// suspendedMayWrite is the whole list of writes a suspended org's member keeps,
// decided once and kept here beside the test, not derived from the code under test.
//   - any DELETE except removing a member of the org or a project: removing a project, app, site,
//     function or key starts and exposes nothing, and lets the member clean up;
//     membership is a write like adding one, so the org guard answers first, and so is taking a policy from a
//     service account;
//   - POST .../pause: stopping compute is what the suspension wants.
func suspendedMayWrite(method, path string) bool {
	if method == http.MethodDelete {
		return !strings.Contains(path, "/members/") && !(strings.Contains(path, "/service-accounts/") && strings.Contains(path, "/policies/"))
	}
	return method == http.MethodPost && strings.HasSuffix(strings.TrimSuffix(path, "/"), "/pause")
}

func suspendedMatrix(t *testing.T, suspended bool) (*chi.Mux, string) {
	t.Helper()
	router, who := suspendedMatrixWho(t, suspended)
	return router, who[callerDeveloper]
}

func suspendedMatrixWho(t *testing.T, suspended bool) (*chi.Mux, callers) {
	t.Helper()
	// App hosting on and the optional handlers wired, so the routes the
	// default matrix leaves unmounted are walked too.
	cfg := config.AppConfig{DeploymentMode: "selfhosted", AppHostingEnabled: true}
	router, who, _, platform := buildMatrixPlatform(t, cfg, func(deps *handlerDeps, platform *fakePlatform) {
		instances := fakestore.NewInstances()
		instances.Create(&domain.DatabaseInstance{ProjectID: matrixProjectA, OrgID: matrixOrgA, Status: "ACTIVE"})
		deps.documentsHandler = handler.NewDocumentBrowserHandler(nil)
		deps.storageHandler = handler.NewStorageHandler(nil, instances)
		deps.s3KeysHandler = handler.NewS3KeysHandler(nil, "")
		deps.orgGuard = orgguard.New(instances, func(context.Context) (map[string]bool, error) {
			if suspended {
				return map[string]bool{matrixOrgA: true}, nil
			}
			return map[string]bool{}, nil
		})
		deps.orgHandler = handler.NewOrgHandler(platform, nil)
		configureOrgHandler(deps.orgHandler, instances, deps.orgGuard, nil, nil)
	})
	mux, ok := router.(*chi.Mux)
	if !ok {
		t.Fatal("buildRouter must return a *chi.Mux")
	}
	who[callerOrgAdmin] = addOrgAdmin(platform)
	return mux, who
}

// addOrgAdmin makes an admin of the matrix org, who is no platform role, and
// returns its session token.
func addOrgAdmin(platform *fakePlatform) string {
	platform.AddMember(matrixOrgA, callerOrgAdminID, domain.OrgRoleAdmin)
	platform.Users[callerOrgAdminID] = &domain.User{ID: callerOrgAdminID, Role: "user", Active: true}
	raw := testutil.FixtureToken(callerOrgAdmin)
	hash := auth.HashToken(raw)
	platform.ByHash[hash] = &domain.AccessToken{TokenHash: hash, UserID: callerOrgAdminID, Scopes: auth.ScopeSession}
	return raw
}

func suspendedRequest(router http.Handler, method, path, token string) (int, string) {
	req := httptest.NewRequest(method, path, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	body, _ := io.ReadAll(w.Body)
	return w.Code, string(body)
}

// suspendedWalk is the two routers of the walk: one whose org owner is
// suspended, one in good standing, and the member's token.
type suspendedWalk struct {
	t                      *testing.T
	suspended, unsuspended http.Handler
	token                  string
}

// check sends one write to both routers and asserts what the gate does with it.
func (w suspendedWalk) check(method, pattern string) {
	w.t.Helper()
	path := concretePath(pattern)
	code, body := suspendedRequest(w.suspended, method, path, w.token)
	refused := code == http.StatusForbidden && strings.Contains(body, orgguard.Message)
	switch {
	case suspendedMayWrite(method, path) && refused:
		w.t.Errorf("%s %s: refused a write the suspended may make", method, pattern)
	case !suspendedMayWrite(method, path) && !refused:
		w.t.Errorf("%s %s: got %d %q for a suspended owner's org, want 403 %q", method, pattern, code, body, orgguard.Message)
	}
	// The same request to an org in good standing must not meet the refusal,
	// or the 403 above says nothing about the gate.
	if code, body := suspendedRequest(w.unsuspended, method, path, w.token); strings.Contains(body, orgguard.Message) {
		w.t.Errorf("%s %s: refused an org in good standing: %d %q", method, pattern, code, body)
	}
}

func isProjectWrite(method, pattern string) bool {
	return strings.Contains(pattern, "{projectId}") && !isPublicProjectRoute(pattern) && isMutating(method)
}

func TestEveryProjectWriteRefusesASuspendedOwnersOrg(t *testing.T) {
	suspended, token := suspendedMatrix(t, true)
	unsuspended, _ := suspendedMatrix(t, false)
	walker := suspendedWalk{t: t, suspended: suspended, unsuspended: unsuspended, token: token}
	checked := 0
	families := map[string]bool{}
	walk := func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !isProjectWrite(method, pattern) {
			return nil
		}
		walker.check(method, pattern)
		checked++
		for _, family := range mountedFamilies {
			families[family] = families[family] || strings.Contains(pattern, family)
		}
		return nil
	}
	if err := chi.Walk(suspended, walk); err != nil {
		t.Fatal(err)
	}
	if checked < len(projectRoutes) {
		t.Fatalf("walked only %d project writes; the router lost mounts", checked)
	}
	for _, family := range mountedFamilies {
		if !families[family] {
			t.Errorf("no write under %s was walked: the route family is unmounted in this test, so nothing pins it", family)
		}
	}
}

// mountedFamilies are the route families that sit behind app hosting or an
// optional handler. The default matrix leaves them unmounted, which once let a
// whole family go unchecked; a family missing from the walk fails the test.
var mountedFamilies = []string{
	"/apps/", "/app-network", "/app-templates", "/registry-credentials", "/domains",
	"/storage/", "/s3-keys", "/documentdb", "/metrics-keys", "/sites", "/functions", "/db-endpoint",
}

func TestSuspendedOwnersOrgStillReadsItsProject(t *testing.T) {
	router, token := suspendedMatrix(t, true)
	code, body := suspendedRequest(router, http.MethodGet, "/api/provision/"+matrixProjectA+"/", token)
	if strings.Contains(body, orgguard.Message) {
		t.Fatalf("a read was refused as suspended: %d %q", code, body)
	}
}

// GET /query runs one statement in a read-only transaction, so a suspended
// org's member can still read their data; POST /query, which can write, is refused.
func TestSuspendedOwnersOrgKeepsReadOnlySQLButNotWritableSQL(t *testing.T) {
	router, token := suspendedMatrix(t, true)
	_, body := suspendedRequest(router, http.MethodGet, "/api/schema/"+matrixProjectA+"/query?sql=select+1", token)
	if strings.Contains(body, orgguard.Message) {
		t.Fatalf("the read-only query was refused as suspended: %q", body)
	}
	code, body := suspendedRequest(router, http.MethodPost, "/api/schema/"+matrixProjectA+"/query", token)
	if code != http.StatusForbidden || !strings.Contains(body, orgguard.Message) {
		t.Fatalf("the writable query: %d %q, want it refused as suspended", code, body)
	}
}

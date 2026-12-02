package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abusetriage"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-756: the triage agent's four routes answer the agent's token and nobody else, and the agent's
// token reaches nothing else. These tests drive the REAL router built by buildRouter.

const (
	triageCallerAnonymous = "anonymous"
	triageCallerSession   = "adminSession"
	triageCallerAdminPAT  = "adminPAT"
	triageCallerDeveloper = "developer"
	triageCallerAuthSvc   = "svcAuth"
	triageCallerReadOnly  = "triageReadOnly"
	triageCallerAgent     = "triageAgent"
	triageAdminID         = "admin-1"
	triageDeveloperID     = "dev-1"
	triageServiceID       = "svc-triage-1"
	triageReadOnlyID      = "svc-triage-ro-1"
	triageAuthServiceID   = "svc-auth-1"
)

// countingTriageStore records what reached the store, so a refused request can be told from an accepted one.
type countingTriageStore struct{ queued, saved, runs int }

func (s *countingTriageStore) Queue(context.Context, float64, int) ([]abusetriage.QueueItem, error) {
	s.queued++
	return nil, nil
}
func (s *countingTriageStore) Facts(context.Context, int64) (abusetriage.Facts, error) {
	return abusetriage.Facts{}, abusetriage.ErrNotFound
}
func (s *countingTriageStore) SaveReport(context.Context, int64, abusetriage.Report, float64, time.Time, int) (abusetriage.Saved, error) {
	s.saved++
	return abusetriage.Saved{ID: 1}, nil
}
func (s *countingTriageStore) RecordTriageRun(context.Context, abusetriage.Run) error {
	s.runs++
	return nil
}

func triageRouter(t *testing.T, store abusetriage.Store) (http.Handler, callers) {
	t.Helper()
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	for id, kind := range map[string]string{triageAdminID: "", triageServiceID: domain.UserKindService, triageReadOnlyID: domain.UserKindService, triageAuthServiceID: domain.UserKindService} {
		platform.Users[id] = &domain.User{ID: id, Role: "platform_admin", Active: true, Kind: kind}
	}
	platform.Users[triageDeveloperID] = &domain.User{ID: triageDeveloperID, Role: "user", Active: true}

	who := callers{triageCallerAnonymous: ""}
	issue := func(name, userID string, tok domain.AccessToken) {
		raw := testutil.FixtureToken(name)
		tok.TokenHash = auth.HashToken(raw)
		tok.UserID = userID
		platform.ByHash[tok.TokenHash] = &tok
		who[name] = raw
	}
	issue(triageCallerSession, triageAdminID, domain.AccessToken{Scopes: auth.ScopeSession})
	issue(triageCallerAdminPAT, triageAdminID, domain.AccessToken{Name: "ci", Scopes: "read,write"})
	issue(triageCallerDeveloper, triageDeveloperID, domain.AccessToken{Scopes: auth.ScopeSession})
	issue(triageCallerAuthSvc, triageAuthServiceID, domain.AccessToken{Name: "svc-auth", Permissions: chartPermissions[svcAuth]})
	issue(triageCallerReadOnly, triageReadOnlyID, domain.AccessToken{Name: "svc-triage-ro", Permissions: []string{"triage:read"}})
	issue(triageCallerAgent, triageServiceID, domain.AccessToken{Name: "svc-triage", Permissions: []string{"triage:read", "triage:write"}})

	deps := matrixDeps(t, instances)
	triageHandler, err := abusetriage.NewHandler(store, abusetriage.Config{GrowthFactor: 2, DailyCap: 10, Now: time.Now, OwnerRefKey: []byte(triageTestKey)})
	if err != nil {
		t.Fatal(err)
	}
	deps.abuseTriageHandler = triageHandler
	return buildRouter(config.AppConfig{DeploymentMode: "selfhosted"}, platform, instances, deps), who
}

const triageReportBody = `{"model":"stub","verdict":"unclear","family":"unknown","confidence":"low","basis":"none","summary":"no public source","sources":[]}`

func triageRunBody() string {
	end := time.Now().UTC()
	return `{"startedAt":"` + end.Add(-time.Minute).Format(time.RFC3339) + `","finishedAt":"` + end.Format(time.RFC3339) + `","seen":1,"reported":1,"errors":0,"outcome":"ok"}`
}

type triageCall struct{ method, path, body string }

var triageCalls = []triageCall{
	{http.MethodGet, "/api/admin/triage/queue", ""},
	{http.MethodGet, "/api/admin/triage/reviews/7/context", ""},
	{http.MethodPost, "/api/admin/triage/reviews/7/report", triageReportBody},
	{http.MethodPost, "/api/admin/triage/runs", triageRunBody()},
}

func doTriage(router http.Handler, call triageCall, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(call.method, call.path, strings.NewReader(call.body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestAbuseTriageRoutesRefuseEveryCallerButTheAgent(t *testing.T) {
	refused := map[string]int{
		triageCallerAnonymous: http.StatusUnauthorized,
		triageCallerSession:   http.StatusForbidden,
		triageCallerAdminPAT:  http.StatusForbidden,
		triageCallerDeveloper: http.StatusForbidden,
		triageCallerAuthSvc:   http.StatusForbidden,
	}
	for caller, want := range refused {
		for _, call := range triageCalls {
			t.Run(caller+" "+call.method+" "+call.path, func(t *testing.T) {
				store := &countingTriageStore{}
				router, who := triageRouter(t, store)
				if rec := doTriage(router, call, who[caller]); rec.Code != want {
					t.Fatalf("got %d, want %d: %s", rec.Code, want, rec.Body)
				}
				if store.queued+store.saved+store.runs != 0 {
					t.Fatal("a refused caller reached the store")
				}
			})
		}
	}
}

func TestAbuseTriageAgentReachesEachRoute(t *testing.T) {
	store := &countingTriageStore{}
	router, who := triageRouter(t, store)
	want := map[string]int{
		"/api/admin/triage/queue":             http.StatusOK,
		"/api/admin/triage/reviews/7/context": http.StatusNotFound,
		"/api/admin/triage/reviews/7/report":  http.StatusCreated,
		"/api/admin/triage/runs":              http.StatusCreated,
	}
	for _, call := range triageCalls {
		if rec := doTriage(router, call, who[triageCallerAgent]); rec.Code != want[call.path] {
			t.Errorf("%s %s: got %d want %d: %s", call.method, call.path, rec.Code, want[call.path], rec.Body)
		}
	}
	if store.queued != 1 || store.saved != 1 || store.runs != 1 {
		t.Fatalf("store saw queue=%d save=%d run=%d", store.queued, store.saved, store.runs)
	}
}

func TestAbuseTriageReadOnlyTokenCannotPostAReport(t *testing.T) {
	store := &countingTriageStore{}
	router, who := triageRouter(t, store)
	for _, call := range triageCalls {
		rec := doTriage(router, call, who[triageCallerReadOnly])
		wantRead := call.method == http.MethodGet
		if wantRead && rec.Code == http.StatusForbidden || !wantRead && rec.Code != http.StatusForbidden {
			t.Errorf("%s %s: got %d", call.method, call.path, rec.Code)
		}
	}
	if store.saved+store.runs != 0 {
		t.Fatal("a read-only token wrote")
	}
}

// The agent's token has no word for an action: every route that suspends, dismisses or reads accounts refuses it.
func TestAbuseTriageAgentTokenReachesNothingElse(t *testing.T) {
	router, who := triageRouter(t, &countingTriageStore{})
	for _, call := range []triageCall{
		{http.MethodPost, "/api/admin/console/users/u1/suspend", `{"reason":"x"}`},
		{http.MethodPost, "/api/admin/behaviour/reviews/7/dismiss", `{"reason":"x"}`},
		{http.MethodGet, "/api/admin/behaviour/reviews", ""},
		{http.MethodGet, "/api/admin/console/users", ""},
		{http.MethodGet, "/api/admin/projects", ""},
		{http.MethodPost, "/api/auth/tokens", `{}`},
	} {
		if rec := doTriage(router, call, who[triageCallerAgent]); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s: got %d, want 403", call.method, call.path, rec.Code)
		}
	}
}

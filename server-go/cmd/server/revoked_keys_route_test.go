package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/revokedkeys"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// noRevokedKeys is an empty revoked list, enough to mount its route.
type noRevokedKeys struct{}

func (noRevokedKeys) RecordRevokedAPIKey(context.Context, domain.RevokedAPIKey) (bool, error) {
	return true, nil
}
func (noRevokedKeys) RemoveRevokedAPIKey(context.Context, domain.RevokedAPIKey) error { return nil }
func (noRevokedKeys) RevokedAPIKeys(context.Context, time.Time) ([]domain.RevokedAPIKey, error) {
	return nil, nil
}
func (noRevokedKeys) SweepRevokedAPIKeys(context.Context, time.Time) error { return nil }

// listingRevokedKeys gives the functions a list, so its route is mounted.
func listingRevokedKeys(functions *handler.FunctionHandler) *handler.FunctionHandler {
	functions.SetRevokedKeys(revokedkeys.New(noRevokedKeys{}, time.Hour))
	return functions
}

// The engine reads the list with its service token through every gate of the
// real router, not only the handler's own.
func TestTheEngineReadsTheRevokedListThroughTheWholeRouter(t *testing.T) {
	router, who := relayRouter(t, &countingSender{}, func(deps *handlerDeps) {
		deps.fnHandler = handler.NewFunctionHandler(nil, nil, nil, nil, nil, "")
		deps.fnHandler.SetRevokedKeys(revokedkeys.New(noRevokedKeys{}, time.Hour))
		// The policy decision answers first on a real install: no row, no route.
		source := newEnforceSource()
		deps.iamEnforce = enforce.New(enforce.Options{Directory: source, Grants: source})
	})
	for caller, want := range map[string]int{
		relayCallerOtherSvc:  http.StatusOK, // the engine's token
		relayCallerAdminPAT:  http.StatusForbidden,
		relayCallerAnonymous: http.StatusUnauthorized,
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/revoked-api-keys", nil)
		if token := who[caller]; token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("%s: %d %s, want %d", caller, w.Code, w.Body.String(), want)
		}
	}
}

func (noRevokedKeys) RecordEndedSessions(context.Context, string, []string, time.Time, time.Time) error {
	return nil
}
func (noRevokedKeys) EndedSessions(context.Context, time.Time) ([]domain.EndedSession, error) {
	return nil, nil
}

// Only a service token holding sessions:end may end sign-ins, through every gate of the real router.
func TestOnlySessionsEndMayEndSignIns(t *testing.T) {
	functions := func(deps *handlerDeps) {
		deps.fnHandler = listingRevokedKeys(handler.NewFunctionHandler(nil, nil, nil, nil, nil, ""))
	}
	router, who := contractRouterWith(t, "ACTIVE", chartPermissions, functions)
	body := `{"projectId":"proj-a","sessionIds":["8f14e45f-ceea-467f-a0f6-3a1b2c4d5e6f"],"expiresAt":"` +
		time.Now().Add(time.Hour).Format(time.RFC3339) + `"}`
	for caller, want := range map[string]int{
		who[svcAuth]:    http.StatusNoContent,
		who[svcGraphql]: http.StatusForbidden,
		"":              http.StatusUnauthorized,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/ended-sessions", strings.NewReader(body))
		if caller != "" {
			req.Header.Set("Authorization", "Bearer "+caller)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("%d %s, want %d", w.Code, w.Body.String(), want)
		}
	}
	// A platform admin's own token is not the auth service's.
	router, people := relayRouter(t, &countingSender{}, functions)
	req := httptest.NewRequest(http.MethodPost, "/api/ended-sessions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+people[relayCallerAdminPAT])
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("admin token: %d %s", w.Code, w.Body.String())
	}
}

// sinceStore records from when the revoked keys are read.
type sinceStore struct {
	storage.PlatformStore
	since atomic.Pointer[time.Time]
}

func (s *sinceStore) RevokedAPIKeys(_ context.Context, since time.Time) ([]domain.RevokedAPIKey, error) {
	s.since.Store(&since)
	return nil, nil
}
func (s *sinceStore) EndedSessions(context.Context, time.Time) ([]domain.EndedSession, error) {
	return nil, nil
}

// Tokens signed before the access lifetime was shortened live an hour: their revoked keys are still read.
func TestAShorterAccessLifetimeStillReadsAnHourOfRevokedKeys(t *testing.T) {
	store := &sinceStore{}
	list := revokedKeyList(config.AppConfig{SigningKeyAccessTTL: 15 * time.Minute}, store)
	if back := time.Since(list.Since()); back < time.Hour || back > 70*time.Minute {
		t.Fatalf("read %v back", back)
	}
	if store.since.Load() == nil {
		t.Fatal("never read")
	}
}

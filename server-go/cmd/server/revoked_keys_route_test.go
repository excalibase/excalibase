package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/revokedkeys"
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

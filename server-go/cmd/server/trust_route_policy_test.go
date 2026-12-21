package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

const (
	freshAccountID      = "fresh-a"
	callerFresh         = "freshAccount"
	callerFreshNarrowed = "freshNarrowedPAT"
	callerFreshLegacy   = "freshLegacyPAT"
)

// withTrustVerify mounts the trust routes over stubs, with no rate limit.
func withTrustVerify(deps *handlerDeps) *handlerDeps {
	deps.trustVerifyHandler = stubTrustVerifyHandler()
	deps.rlTrustVerify = func(next http.Handler) http.Handler { return next }
	return deps
}

// gatedTrustRouter is the trust routes behind the enforcing gate, as production mounts them, with an account
// that has just signed up: no organisation, no project, no trust.
func gatedTrustRouter(t *testing.T, flags features.Flags) (http.Handler, map[string]string) {
	t.Helper()
	tokens := map[string]string{}
	router, _, _, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "cloud"}, func(deps *handlerDeps, platform *fakePlatform) {
		platform.Users[freshAccountID] = &domain.User{ID: freshAccountID, Role: "user", Active: true}
		for name, token := range map[string]domain.AccessToken{
			callerFresh:         {Scopes: auth.ScopeSession},
			callerFreshNarrowed: {Scopes: auth.ScopeRead},
			callerFreshLegacy:   {},
		} {
			raw := testutil.FixtureToken(name)
			token.TokenHash, token.UserID = auth.HashToken(raw), freshAccountID
			platform.ByHash[token.TokenHash] = &token
			tokens[name] = raw
		}
		source := newEnforceSource()
		source.matrixIAM.platform = platform
		deps.iamEnforce = enforce.New(enforce.Options{Directory: source, Grants: source})
		deps.features = flags
		withTrustVerify(deps)
	})
	return router, tokens
}

var trustRoutes = []struct{ method, path string }{
	{http.MethodGet, "/api/trust/"},
	{http.MethodPost, "/api/trust/github/start"},
}

// EXC-1073: a new account on the limited trial must be able to read its state and start verifying.
func TestFreshAccountCanReadAndStartTrustThroughTheGate(t *testing.T) {
	router, tokens := gatedTrustRouter(t, features.NewStatic(features.LimitedTrial))

	code, body := suspendedRequest(router, http.MethodGet, "/api/trust/", tokens[callerFresh])
	if code != http.StatusOK || !strings.Contains(body, `"state":"limited"`) {
		t.Errorf("read the trust state: %d %s", code, body)
	}
	code, body = suspendedRequest(router, http.MethodPost, "/api/trust/github/start", tokens[callerFresh])
	if code != http.StatusOK || !strings.Contains(body, "github.example") {
		t.Errorf("start verifying: %d %s", code, body)
	}
	for _, route := range trustRoutes {
		if code, body := suspendedRequest(router, route.method, route.path, ""); code != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s: %d %s, want 401", route.method, route.path, code, body)
		}
		for _, caller := range []string{callerFreshNarrowed, callerFreshLegacy} {
			if code, body := suspendedRequest(router, route.method, route.path, tokens[caller]); code != http.StatusForbidden {
				t.Errorf("%s %s %s: %d %s, want 403", caller, route.method, route.path, code, body)
			}
		}
	}
}

// With the trial off the routes still look unmounted to a signed-in account.
func TestTrustRoutesStayNotFoundThroughTheGateWhileTheTrialIsOff(t *testing.T) {
	router, tokens := gatedTrustRouter(t, features.NewStatic())
	for _, route := range trustRoutes {
		if code, body := suspendedRequest(router, route.method, route.path, tokens[callerFresh]); code != http.StatusNotFound {
			t.Errorf("%s %s: %d %s, want 404", route.method, route.path, code, body)
		}
	}
}

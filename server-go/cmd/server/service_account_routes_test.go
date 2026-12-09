package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

const (
	serviceAccountID      = "sa-matrix"
	serviceAccountName    = "deploy-bot"
	serviceAccountRefusal = `{"error":"a service account may not call this endpoint"}`
)

// serviceAccountKeyOf is the one key every service-account principal of the matrix presents; its account
// belongs to org A, the org the matrix routes name.
var serviceAccountKeyOf = func() auth.ServiceAccountKey {
	key, err := auth.GenerateServiceAccountKey()
	if err != nil {
		panic(err)
	}
	return key
}()

func init() { gateRefusalBodies[serviceAccountRefusal] = true }

func serviceAccountPrincipal(platform *fakePlatform) principal {
	platform.addServiceAccountKey(&domain.ServiceAccountKey{
		KeyID: serviceAccountKeyOf.KeyID, ServiceAccountID: serviceAccountID, OrgID: matrixOrgA,
		SecretHash: auth.HashAccessKeySecret(serviceAccountKeyOf.Secret), Status: domain.TokenStatusActive,
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})
	return principal{Principal: routepolicy.Principal{Name: "serviceAccountKey", ServiceAccount: true}, token: serviceAccountKeyOf.Raw}
}

func isServiceAccountRefusal(code int, body string) bool {
	return code == http.StatusForbidden && strings.TrimSpace(body) == serviceAccountRefusal
}

// TestServiceAccountNeverCrashesARoute drives every row with a service account key and the flag on: a public row
// answers as it answers anyone, every other row answers 403 from the gate, and none answers 500.
func TestServiceAccountNeverCrashesARoute(t *testing.T) {
	harness, _ := policyRouter(t)
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	for key, row := range index {
		if key.Method == http.MethodOptions {
			continue // a preflight is answered by the CORS layer, above authentication
		}
		path := concreteRequestPath(key.Pattern)
		code, body := harness.request(key.Method, path, serviceAccountKeyOf.Raw)
		if row.Auth == routepolicy.AuthPublic {
			assertAnswersLikeAnyone(t, harness, key, path, code, body)
		} else if !isServiceAccountRefusal(code, body) {
			t.Errorf("%s: %d %q, want the gate's 403 (never a 500)", key, code, strings.TrimSpace(body))
		}
	}
}

func assertAnswersLikeAnyone(t *testing.T, harness *policyHarness, key routepolicy.Key, path string, code int, body string) {
	t.Helper()
	anonCode, anonBody := harness.request(key.Method, path, "")
	if code != anonCode || (key.Pattern != "/metrics" && body != anonBody) {
		t.Errorf("%s: a service account got %d %q, anyone gets %d %q", key, code, body, anonCode, anonBody)
	}
}

func TestServiceAccountPrincipalReachesTheGate(t *testing.T) {
	harness, _ := policyRouter(t)
	code, body := harness.request(http.MethodGet, "/api/auth/me", serviceAccountKeyOf.Raw)
	if !isServiceAccountRefusal(code, body) {
		t.Fatalf("%d %q: a verified key must be refused by the gate, not as an unauthenticated caller", code, body)
	}
	other, _ := auth.GenerateServiceAccountKey()
	code, body = harness.request(http.MethodGet, "/api/auth/me", other.Raw)
	if code != http.StatusUnauthorized || isServiceAccountRefusal(code, body) {
		t.Fatalf("an unknown key answered %d %q, want 401 as a bad access key does", code, body)
	}
}

func TestServiceAccountKeyWithTheFlagOffIsRefusedLikeAnUnknownKey(t *testing.T) {
	harness, _ := policyRouterTweaked(t, func(*domain.DatabaseInstance) {}, func(deps *handlerDeps) {
		deps.features = featuresWithout(features.IAM)
	})
	unknown, _ := auth.GenerateServiceAccountKey()
	for _, path := range []string{"/api/auth/me", "/api/orgs/", "/mcp", "/healthz"} {
		code, body := harness.request(http.MethodGet, path, serviceAccountKeyOf.Raw)
		wantCode, wantBody := harness.request(http.MethodGet, path, unknown.Raw)
		if code != wantCode || body != wantBody || isServiceAccountRefusal(code, body) {
			t.Errorf("%s: flag off answered %d %q, an unknown key gets %d %q", path, code, body, wantCode, wantBody)
		}
	}
}

func featuresWithout(off features.Feature) features.Flags {
	var on []features.Feature
	for _, feature := range features.All() {
		if feature != off {
			on = append(on, feature)
		}
	}
	return features.NewStatic(on...)
}

func TestServiceAccountCannotSignIn(t *testing.T) {
	harness, _ := policyRouter(t)
	for _, username := range []string{serviceAccountName, serviceAccountID} {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"`+username+`","password":"`+serviceAccountKeyOf.Secret+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+serviceAccountKeyOf.Raw)
		w := httptest.NewRecorder()
		harness.reseed()
		harness.router.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 {
			t.Fatalf("login as %q answered %d with %d cookies: %s", username, w.Code, len(w.Result().Cookies()), w.Body)
		}
	}
}

// The writes a service account must never make are each refused by the gate and change nothing.
func TestServiceAccountCannotCreateOrgAcceptInviteOrMintAKey(t *testing.T) {
	harness, _ := policyRouter(t)
	orgsBefore := len(harness.platform.ByID)
	tokensBefore := len(harness.platform.ByHash)
	for _, call := range []struct{ method, path string }{
		{http.MethodPost, "/api/orgs/"},
		{http.MethodPost, "/api/orgs/invites/accept"},
		{http.MethodPost, "/api/auth/tokens/"},
		{http.MethodPost, "/api/auth/tokens/anything/rotate"},
		{http.MethodDelete, "/api/auth/tokens/anything"},
		{http.MethodGet, "/api/auth/tokens/"},
	} {
		code, body := harness.request(call.method, call.path, serviceAccountKeyOf.Raw)
		if !isServiceAccountRefusal(code, body) {
			t.Errorf("%s %s: %d %q", call.method, call.path, code, body)
		}
	}
	if len(harness.platform.ByID) != orgsBefore || len(harness.platform.ByHash) != tokensBefore {
		t.Fatal("a refused call changed the platform")
	}
}

func TestServiceAccountCannotBeAnOrgMember(t *testing.T) {
	harness, principals := policyRouter(t)
	owner := principalNamed(t, principals, "orgOwner")
	code, _ := harness.request(http.MethodPatch, "/api/orgs/"+matrixOrgA+"/members/"+serviceAccountID, owner.token)
	if code == http.StatusOK {
		t.Fatalf("an owner changed the role of a service account in org: %d", code)
	}
	if member, _ := harness.platform.GetOrgMember(context.Background(), matrixOrgA, serviceAccountID); member != nil {
		t.Fatalf("service account became a member: %+v", member)
	}
}

func TestMixedCredentialsAreNeverAUnion(t *testing.T) {
	harness, principals := policyRouter(t)
	owner := principalNamed(t, principals, "orgOwner")
	send := func(header, cookie string) (int, string) {
		harness.reseed()
		req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
		if header != "" {
			req.Header.Set("Authorization", "Bearer "+header)
		}
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
		}
		w := httptest.NewRecorder()
		harness.router.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	if code, body := send(serviceAccountKeyOf.Raw, owner.token); !isServiceAccountRefusal(code, body) {
		t.Fatalf("service account header with an owner's session cookie: %d %q", code, body)
	}
	if code, body := send(owner.token, serviceAccountKeyOf.Raw); code != http.StatusOK || isServiceAccountRefusal(code, body) {
		t.Fatalf("owner header with a service account cookie: %d %q", code, body)
	}
	if code, _ := send("", serviceAccountKeyOf.Raw); code != http.StatusUnauthorized {
		t.Fatalf("a service account key in the cookie alone: %d", code)
	}
	bad, _ := auth.GenerateServiceAccountKey()
	if code, _ := send(bad.Raw, owner.token); code != http.StatusUnauthorized {
		t.Fatalf("a bad key must not fall back to the cookie: %d", code)
	}
}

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
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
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
		ExpiresAt: time.Now().Add(24 * time.Hour), AccountDisabled: platform.accounts.keyDisabled,
	})
	return principal{Principal: routepolicy.Principal{Name: "serviceAccountKey", ServiceAccount: true}, token: serviceAccountKeyOf.Raw}
}

func isServiceAccountRefusal(code int, body string) bool {
	return code == http.StatusForbidden && strings.TrimSpace(body) == serviceAccountRefusal
}

// TestServiceAccountNeverCrashesARoute drives every row with a service account key and the flag on, in a world
// where its org holds projects: a public row answers as it answers anyone, a row that does not say yes answers
// 403 from the gate, a row that does is refused by the decision for an account that holds no policy, and none
// answers 500.
func TestServiceAccountNeverCrashesARoute(t *testing.T) {
	world := newAccountWorld(t)
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	for key, row := range index {
		if key.Method == http.MethodOptions {
			continue // a preflight is answered by the CORS layer, above authentication
		}
		path := concreteRequestPath(key.Pattern)
		code, body := world.call(key.Method, path)
		switch {
		case row.Auth == routepolicy.AuthPublic:
			assertAnswersLikeAnyone(t, world.policyHarness, key, path, code, body)
		case row.ServiceAccount && row.Param == routepolicy.ParamProject:
			if code != http.StatusNotFound || strings.TrimSpace(body) != bodyNoSuchProject {
				t.Errorf("%s: %d %q, want the decision's refusal of an account with no policy", key, code, strings.TrimSpace(body))
			}
		case row.ServiceAccount:
			if code != http.StatusOK {
				t.Errorf("%s: %d %q, a route with no tenant answers every account", key, code, strings.TrimSpace(body))
			}
		case !isServiceAccountRefusal(code, body):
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
	code, body := harness.request(http.MethodGet, "/api/auth/tokens/", serviceAccountKeyOf.Raw)
	if !isServiceAccountRefusal(code, body) {
		t.Fatalf("%d %q: a verified key must be refused by the gate, not as an unauthenticated caller", code, body)
	}
	other, _ := auth.GenerateServiceAccountKey()
	code, body = harness.request(http.MethodGet, "/api/auth/tokens/", other.Raw)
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

// A person whose username is the account's name, or its id, exists and can sign in with their own password; the
// account's key secret is no password for either of them, and no name of an account is a username.
func TestServiceAccountCannotSignIn(t *testing.T) {
	const userPassword = "fake-user-password-1"
	hash, err := auth.HashPassword(userPassword)
	if err != nil {
		t.Fatal(err)
	}
	verified := time.Now()
	harness, _ := policyRouterTweaked(t, func(*domain.DatabaseInstance) {}, func(deps *handlerDeps) {
		users := fakestore.NewUsers()
		for id, username := range map[string]string{"usr-clash-name": serviceAccountName, "usr-clash-id": serviceAccountID} {
			users.Add(&domain.User{ID: id, Username: username, Email: id + "@example.test", PasswordHash: hash, Role: "user", Active: true, EmailVerifiedAt: &verified})
		}
		deps.authHandler = handler.NewAuthHandler(users, &policyTokenStore{Tokens: fakestore.NewTokens()})
	})
	harness.platform.addServiceAccountKey(&domain.ServiceAccountKey{
		KeyID: serviceAccountKeyOf.KeyID, ServiceAccountID: serviceAccountID, OrgID: matrixOrgA,
		SecretHash: auth.HashAccessKeySecret(serviceAccountKeyOf.Secret), Status: domain.TokenStatusActive, ExpiresAt: time.Now().Add(time.Hour),
	})
	login := func(username, password, bearer string) (int, int) {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"`+username+`","password":"`+password+`"}`))
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		harness.reseed()
		harness.router.ServeHTTP(w, req)
		return w.Code, len(w.Result().Cookies())
	}
	for _, username := range []string{serviceAccountName, serviceAccountID} {
		if code, cookies := login(username, userPassword, ""); code != http.StatusOK || cookies == 0 {
			t.Fatalf("the person named %q cannot sign in with their own password: %d, %d cookies", username, code, cookies)
		}
		for _, bearer := range []string{"", serviceAccountKeyOf.Raw} {
			if code, cookies := login(username, serviceAccountKeyOf.Secret, bearer); code != http.StatusUnauthorized || cookies != 0 {
				t.Errorf("the key secret signed in as %q (key sent: %v): %d, %d cookies", username, bearer != "", code, cookies)
			}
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

// A person whose user id is the account's id is an Owner of the org; that membership is theirs. The account has
// no role from it, from any member row or from its org's people: only its policies answer for it.
func TestServiceAccountCannotBeAnOrgMember(t *testing.T) {
	world := newAccountWorld(t)
	world.platform.AddMember(matrixOrgA, serviceAccountID, domain.OrgRoleOwner)
	world.platform.accounts.hold(matrixOrgA, serviceAccountID)
	if member, _ := world.platform.GetOrgMember(context.Background(), matrixOrgA, serviceAccountID); member == nil {
		t.Fatal("the clashing member row was not seeded")
	}
	for _, path := range []string{"/api/orgs/" + matrixOrgA + "/members/", "/api/orgs/" + matrixOrgA + "/"} {
		if code, body := world.call(http.MethodGet, path); !isServiceAccountRefusal(code, body) {
			t.Errorf("%s: %d %q", path, code, body)
		}
	}
	for _, c := range markedCalls(t) {
		if !c.tenant() {
			continue
		}
		if code, body := world.call(c.method, c.path); code != http.StatusNotFound || strings.TrimSpace(body) != bodyNoSuchProject {
			t.Errorf("%s %s: %d %s", c.method, c.pattern, code, strings.TrimSpace(body))
		}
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
	if code, body := send(serviceAccountKeyOf.Raw, owner.token); code != http.StatusOK || !strings.Contains(body, `"kind":"service_account"`) || strings.Contains(body, policyOwnerID) {
		t.Fatalf("service account header with an owner's session cookie answered as the owner: %d %q", code, body)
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

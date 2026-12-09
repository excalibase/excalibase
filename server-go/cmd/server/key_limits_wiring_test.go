package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// rotateUntilRefused rotates a freshly made token again and again and returns
// the attempt that was answered 429, or 0 when none was within attempts.
func rotateUntilRefused(t *testing.T, flags features.Flags, attempts int, startWithKey bool) int {
	t.Helper()
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, instances, platform, edgefn.NewFunctionStore(t.TempDir()))
	deps.features = flags
	deps.authHandler.SetAccessKeyFlags(flags)
	router := buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps)
	caller := principalNamed(t, policyPrincipals(platform), "orgDeveloper")
	send := func(method, path, bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(`{"name":"ci","scopes":["read"]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	wantKey := startWithKey || flags.Enabled(context.Background(), features.AccessKeys)
	var current string
	if startWithKey {
		current = seedAccessKey(t, platform, caller.token)
	} else {
		minted := send(http.MethodPost, "/api/auth/tokens/", caller.token)
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint answered %d", minted.Code)
		}
		current = rotationIDOf(t, minted.Body.String(), wantKey)
	}
	for i := 1; i <= attempts; i++ {
		rec := send(http.MethodPost, "/api/auth/tokens/"+current+"/rotate", caller.token)
		if rec.Code == http.StatusTooManyRequests {
			return i
		}
		if rec.Code != http.StatusCreated {
			t.Fatalf("rotation %d answered %d: %s", i, rec.Code, rec.Body.String())
		}
		current = rotationIDOf(t, rec.Body.String(), wantKey)
	}
	return 0
}

// rotationIDOf is the path id of the credential a response issued, which must
// be an access key exactly when wantKey says so.
func rotationIDOf(t *testing.T, body string, wantKey bool) string {
	t.Helper()
	var issued struct {
		AccessKeyID string `json:"accessKeyId"`
		Token       string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &issued); err != nil {
		t.Fatalf("response %s: %v", body, err)
	}
	if wantKey != (issued.AccessKeyID != "") {
		t.Fatalf("access key issued = %v, want %v: %s", issued.AccessKeyID != "", wantKey, body)
	}
	if issued.AccessKeyID != "" {
		return issued.AccessKeyID
	}
	return auth.HashToken(issued.Token)
}

// seedAccessKey stores an access key owned by the bearer's user, as one made while the flag was on.
func seedAccessKey(t *testing.T, platform *fakePlatform, bearer string) string {
	t.Helper()
	owner := platform.Tokens.ByHash[auth.HashToken(bearer)]
	key, err := auth.GenerateAccessKey()
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(30 * 24 * time.Hour)
	platform.Tokens.ByHash[key.KeyID] = &domain.AccessToken{
		TokenHash: key.KeyID, TokenPrefix: key.KeyID, KeyID: key.KeyID, UserID: owner.UserID, Name: "ci",
		Scopes: "read", SecretHash: auth.HashAccessKeySecret(key.Secret), Status: domain.TokenStatusActive, ExpiresAt: &expires,
	}
	return key.KeyID
}

func tokenFrom(t *testing.T, body string) string {
	t.Helper()
	const marker = `"token":"`
	start := strings.Index(body, marker)
	if start < 0 {
		t.Fatalf("no token in %s", body)
	}
	rest := body[start+len(marker):]
	return rest[:strings.Index(rest, `"`)]
}

func TestKeyRotationSpendsTheCreateBudgetWhenKeysAreOn(t *testing.T) {
	if refusedAt := rotateUntilRefused(t, features.NewStatic(features.AccessKeys), tokenCreateBudget+5, false); refusedAt == 0 || refusedAt > tokenCreateBudget {
		t.Fatalf("rotation was refused at %d, want within the budget of %d", refusedAt, tokenCreateBudget)
	}
}

func TestAccessKeyRotationSpendsTheCreateBudgetWithTheFlagOff(t *testing.T) {
	if refusedAt := rotateUntilRefused(t, features.NewStatic(), tokenCreateBudget+5, true); refusedAt != tokenCreateBudget+1 {
		t.Fatalf("an access key rotation was refused at %d, want after the budget of %d", refusedAt, tokenCreateBudget)
	}
}

func TestLegacyTokenRotationIsUnlimitedWithTheFlagOff(t *testing.T) {
	if refusedAt := rotateUntilRefused(t, features.NewStatic(), tokenCreateBudget+5, false); refusedAt != 0 {
		t.Fatalf("flag off refused a rotation at %d", refusedAt)
	}
}

func deprecationHeaderOf(t *testing.T, flags features.Flags) string {
	t.Helper()
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, instances, platform, edgefn.NewFunctionStore(t.TempDir()))
	deps.features = flags
	router := buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps)
	caller := principalNamed(t, policyPrincipals(platform), "orgDeveloper")
	mint := httptest.NewRequest(http.MethodPost, "/api/auth/tokens/", strings.NewReader(`{"name":"ci","scopes":["read"]}`))
	mint.Header.Set("Content-Type", "application/json")
	mint.Header.Set("Authorization", "Bearer "+caller.token)
	minted := httptest.NewRecorder()
	router.ServeHTTP(minted, mint)
	req := httptest.NewRequest(http.MethodGet, "/api/auth/tokens/", nil)
	req.Header.Set("Authorization", "Bearer "+tokenFrom(t, minted.Body.String()))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("listing answered %d", rec.Code)
	}
	return rec.Header().Get("Deprecation")
}

func TestLegacyTokenDeprecationHeaderFollowsTheFlag(t *testing.T) {
	if got := deprecationHeaderOf(t, features.NewStatic(features.AccessKeys)); got == "" {
		t.Fatal("a legacy token got no Deprecation header with access keys on")
	}
	if got := deprecationHeaderOf(t, features.NewStatic()); got != "" {
		t.Fatalf("flag off still sent Deprecation: %q", got)
	}
}

func TestKeyFailuresBothBoundAndAuditRefusedKeys(t *testing.T) {
	var _ auth.FailureGuard = (*keyFailures)(nil)
	var _ auth.FailedKeyRecorder = (*keyFailures)(nil)
}

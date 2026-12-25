package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/golang-jwt/jwt/v5"
)

// EXC-730: credentials that must never open a route, whichever route it is.
// An end-user token belongs to one project's app; an expired or revoked key
// belongs to no one.

const (
	functionsPrefix = "/functions/v1/"
	storagePrefix   = "/storage/v1/"
	endUserKnown    = "end-user JWT"
)

// FindByAccessKeyID lets the fake platform resolve access keys, which are
// stored under their public id.
func (p *fakePlatform) FindByAccessKeyID(_ context.Context, keyID string) (*domain.AccessToken, error) {
	return p.ByHash[keyID], nil
}

// endUserToken signs what the auth service signs for an app user of project.
func endUserToken(t *testing.T, key *ecdsa.PrivateKey, project string, change func(jwt.MapClaims)) string {
	t.Helper()
	claims := jwt.MapClaims{
		"iss": "excalibase", "sub": "app-user-1", "userId": 1, "role": "authenticated",
		"projectId": project, "aud": []string{handler.DefaultAudPrefix + project}, "token_use": "access", "exp": time.Now().Add(time.Hour).Unix(),
	}
	if change != nil {
		change(claims)
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodES256, claims).SignedString(key)
	if err != nil {
		t.Fatalf("sign end-user token: %v", err)
	}
	return signed
}

// foreignEndUserTokens are tokens that look like an app user's but were never
// issued for project A to use: another project's, a refresh token, an expired
// one, one signed by a stranger's key, one signed with no key at all.
func foreignEndUserTokens(t *testing.T) map[string]string {
	t.Helper()
	signer := policySigningKey(t)
	stranger, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	unsigned, err := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"projectId": matrixProjectA, "token_use": "access", "role": "service_role", "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"another project's token":     endUserToken(t, signer, matrixProjectB, nil),
		"a refresh token":             endUserToken(t, signer, matrixProjectA, func(c jwt.MapClaims) { c["token_use"] = "refresh" }),
		"an expired token":            endUserToken(t, signer, matrixProjectA, func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Minute).Unix() }),
		"a stranger's signature":      endUserToken(t, stranger, matrixProjectA, nil),
		"an unsigned token":           unsigned,
		"A's claim with B's audience": endUserToken(t, signer, matrixProjectA, func(c jwt.MapClaims) { c["aud"] = []string{handler.DefaultAudPrefix + matrixProjectB} }),
		"B's claim with A's audience": endUserToken(t, signer, matrixProjectB, func(c jwt.MapClaims) { c["aud"] = []string{handler.DefaultAudPrefix + matrixProjectA} }),
		"a token naming no project":   endUserToken(t, signer, "", nil),
	}
}

func endUserGated(pattern string) bool {
	return (strings.HasPrefix(pattern, functionsPrefix) || strings.HasPrefix(pattern, storagePrefix)) &&
		!strings.HasPrefix(pattern, storagePrefix+"object/") && !strings.HasPrefix(pattern, storagePrefix+"public-origin/")
}

// TestAnEndUserTokenOfAnotherProjectOpensNothingOfThisOne: the routes that take
// an app user's JWT bind it to the project in the path.
func TestAnEndUserTokenOfAnotherProjectOpensNothingOfThisOne(t *testing.T) {
	h := newRegressionHarness(t)
	checked := 0
	for name, token := range foreignEndUserTokens(t) {
		for _, key := range h.routable(t) {
			if !endUserGated(key.Pattern) || key.Method == http.MethodTrace {
				continue
			}
			checked++
			code, body := h.send(key.Method, concreteRequestPath(key.Pattern), token, nil)
			if code != http.StatusUnauthorized {
				t.Errorf("%s with %s: got %d %.80q, want 401", key, name, code, body)
			}
		}
	}
	if checked < 30 {
		t.Fatalf("only %d end-user calls checked", checked)
	}
}

// TestTheEndUserTokenOfThisProjectReallyPassesItsGate is the control for the
// walk above: it fails if the token were refused for being malformed.
func TestTheEndUserTokenOfThisProjectReallyPassesItsGate(t *testing.T) {
	h := newRegressionHarness(t)
	token := endUserToken(t, policySigningKey(t), matrixProjectA, nil)
	passed := 0
	for _, key := range h.routable(t) {
		if !endUserGated(key.Pattern) || key.Method == http.MethodTrace || key.Method == http.MethodOptions {
			continue
		}
		if code, _ := h.send(key.Method, concreteRequestPath(key.Pattern), token, nil); code != http.StatusUnauthorized {
			passed++
		}
	}
	if passed < 10 {
		t.Fatalf("a valid end-user token passed the gate on only %d routes", passed)
	}
}

// TestAnEndUserTokenIsNoCredentialOnAnyOtherRoute: a valid app-user JWT for
// project A is not a Studio credential, so every other route refuses it.
func TestAnEndUserTokenIsNoCredentialOnAnyOtherRoute(t *testing.T) {
	h := newRegressionHarness(t)
	token := endUserToken(t, policySigningKey(t), matrixProjectA, nil)
	checked := 0
	for _, key := range h.routable(t) {
		if _, public := anonymousMayReach[key.String()]; public || endUserGated(key.Pattern) || key.Method == http.MethodTrace {
			continue
		}
		checked++
		code, body := h.send(key.Method, concreteRequestPath(key.Pattern), token, nil)
		if !unauthenticated(code, body) {
			t.Errorf("%s with an app user's token: got %d %.80q, want a gate refusal as for no credential", key, code, body)
		}
	}
	if checked < 300 {
		t.Fatalf("only %d routes checked", checked)
	}
}

// accessKey registers an access key for userID, changed by change, and returns
// what a client presents. A key is stored under its public id.
func (h *regressionHarness) accessKey(t *testing.T, userID string, change func(*domain.AccessToken)) string {
	t.Helper()
	generated, err := auth.GenerateAccessKey()
	if err != nil {
		t.Fatal(err)
	}
	row := domain.AccessToken{
		TokenHash: generated.KeyID, KeyID: generated.KeyID, UserID: userID,
		SecretHash: auth.HashAccessKeySecret(generated.Secret), Name: "regression",
	}
	if change != nil {
		change(&row)
	}
	reseed := h.reseed
	register := func() {
		stored := row
		h.platform.ByHash[generated.KeyID] = &stored
	}
	h.reseed = func() { reseed(); register() }
	return generated.Raw
}

// deadCredentials are tokens and keys that once opened routes and no longer do.
func (h *regressionHarness) deadCredentials(t *testing.T) map[string]string {
	t.Helper()
	past := time.Now().Add(-time.Hour)
	wrongSecret := h.accessKey(t, policyOwnerID, nil)
	wrongSecret = wrongSecret[:len(wrongSecret)-1] + string(rune('A'+(wrongSecret[len(wrongSecret)-1]-'A'+1)%26))
	return map[string]string{
		"a revoked access key":     h.accessKey(t, policyOwnerID, func(k *domain.AccessToken) { k.Status = domain.TokenStatusRevoked }),
		"an expired access key":    h.accessKey(t, policyOwnerID, func(k *domain.AccessToken) { k.ExpiresAt = &past }),
		"a wrong secret":           wrongSecret,
		"an expired PAT":           h.mcpPAT("dead-expired-pat", policyOwnerID, domain.AccessToken{ExpiresAt: &past}),
		"an expired session":       h.mcpPAT("dead-expired-session", policyOwnerID, domain.AccessToken{Scopes: auth.ScopeSession, ExpiresAt: &past}),
		"a deleted token":          "exc730-token-that-was-deleted",
		"an access key never made": func() string { k, _ := auth.GenerateAccessKey(); return k.Raw }(),
	}
}

// TestADeadCredentialIsRefusedOnEveryRoute: whatever the route, a revoked or
// expired credential is answered as no credential at all.
func TestADeadCredentialIsRefusedOnEveryRoute(t *testing.T) {
	t.Parallel()
	h := newRegressionHarness(t)
	dead := h.deadCredentials(t)
	live := h.accessKey(t, policyOwnerID, nil)
	if code, body := h.mcpRPC(live, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); code != http.StatusOK {
		t.Fatalf("a live access key was refused (%d %.80q): the walk proves nothing", code, body)
	}
	for name, token := range dead {
		for _, key := range h.routable(t) {
			if _, public := anonymousMayReach[key.String()]; public || key.Method == http.MethodTrace {
				continue
			}
			code, body := h.send(key.Method, concreteRequestPath(key.Pattern), token, nil)
			if !unauthenticated(code, body) {
				t.Errorf("%s with %s: got %d %.80q, want a gate refusal as for no credential", key, name, code, body)
			}
		}
	}
}

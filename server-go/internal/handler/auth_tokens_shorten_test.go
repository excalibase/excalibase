package handler

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/middleware"
)

const shortenSuffix = "/expire"

func (f *subsetFixture) shortenAsAdmin(target, body string) (int, map[string]interface{}) {
	session := f.authenticateAs("admin-login", auth.ScopeSession, "")
	w := doAuthRequest(f.router, http.MethodPost, routeTokens+"/"+auth.HashToken(target)+shortenSuffix, session, body)
	var resp map[string]interface{}
	_ = json.NewDecoder(w.Body).Decode(&resp)
	return w.Code, resp
}

func (f *subsetFixture) expiryOf(raw string) *time.Time {
	return f.tokens.tokens[auth.HashToken(raw)].ExpiresAt
}

func TestShortenToken_OldTokenExpiresInTheWindowAndIsNotRevoked(t *testing.T) {
	f := newSubsetFixture(t, "platform_admin")
	f.addServicePrincipal()
	later := time.Now().Add(5 * rotationDay)
	old := f.storeServiceTokenWindow("svc-old", time.Now().Add(-rotationDay), &later)

	code, resp := f.shortenAsAdmin(old, `{"expiresInSeconds":7200}`)
	if code != http.StatusOK {
		t.Fatalf("shorten: got %d %v", code, resp)
	}
	got := f.expiryOf(old)
	if got == nil {
		t.Fatal("the token was revoked or lost its expiry; it must stay, expiring in 2h")
	}
	if d := time.Until(*got); d < 7190*time.Second || d > 7200*time.Second {
		t.Errorf("expires in %v, want about 2h", d)
	}
}

func TestShortenToken_ANeverExpiringOriginalIsCappedToo(t *testing.T) {
	f := newSubsetFixture(t, "platform_admin")
	f.addServicePrincipal()
	orig := f.storeServiceTokenWindow("svc-orig", time.Now().Add(-60*rotationDay), nil)

	if code, resp := f.shortenAsAdmin(orig, `{"expiresInSeconds":7200}`); code != http.StatusOK {
		t.Fatalf("shorten: got %d %v", code, resp)
	}
	if got := f.expiryOf(orig); got == nil || time.Until(*got) > 7200*time.Second {
		t.Errorf("a never-expiring token must end within 2h, got %v", got)
	}
}

// Never extended: a token that ends sooner keeps its own end.
func TestShortenToken_NeverExtendsAnExpiry(t *testing.T) {
	f := newSubsetFixture(t, "platform_admin")
	f.addServicePrincipal()
	soon := time.Now().Add(30 * time.Minute)
	old := f.storeServiceTokenWindow("svc-soon", time.Now().Add(-rotationDay), &soon)

	code, resp := f.shortenAsAdmin(old, `{"expiresInSeconds":7200}`)
	if code != http.StatusOK {
		t.Fatalf("shorten: got %d %v", code, resp)
	}
	if got := f.expiryOf(old); got == nil || !got.Equal(soon) {
		t.Errorf("expiry moved from %v to %v; it must never be extended", soon, got)
	}
}

func TestShortenToken_RefusesAWindowOutsideTheBounds(t *testing.T) {
	f := newSubsetFixture(t, "platform_admin")
	f.addServicePrincipal()
	later := time.Now().Add(5 * rotationDay)
	old := f.storeServiceTokenWindow("svc-bounds", time.Now().Add(-rotationDay), &later)

	for _, body := range []string{`{}`, `{"expiresInSeconds":0}`, `{"expiresInSeconds":-5}`, `{"expiresInSeconds":7201}`, `not json`} {
		if code, _ := f.shortenAsAdmin(old, body); code != http.StatusBadRequest {
			t.Errorf("body %q answered %d, want 400", body, code)
		}
	}
	if got := f.expiryOf(old); got == nil || !got.Equal(later) {
		t.Errorf("a refused request changed the expiry: %v", got)
	}
}

func TestShortenToken_RefusesAnExpiredToken(t *testing.T) {
	f := newSubsetFixture(t, "platform_admin")
	f.addServicePrincipal()
	gone := time.Now().Add(-time.Hour)
	old := f.storeServiceTokenWindow("svc-gone", time.Now().Add(-10*rotationDay), &gone)
	if code, _ := f.shortenAsAdmin(old, `{"expiresInSeconds":7200}`); code != http.StatusConflict {
		t.Errorf("got %d, want 409", code)
	}
}

// Control: another person's token is not an admin's to shorten.
func TestShortenToken_APersonalTokenOfAnotherUserIsRefused(t *testing.T) {
	f := newTokenFixture(t)
	other := f.mint(nameCI, "someone-else", scopesReadWrite, nil)
	caller := f.mint("caller", tokenUser, scopesReadWrite, nil)
	w := doAuthRequest(f.r, "POST", routeAuthTokens+"/"+auth.HashToken(other)+shortenSuffix, caller, `{"expiresInSeconds":60}`)
	if w.Code != http.StatusForbidden && w.Code != http.StatusNotFound {
		t.Errorf("got %d, want 403 or 404", w.Code)
	}
	if f.ts.tokens[auth.HashToken(other)].ExpiresAt != nil {
		t.Error("another user's token was shortened")
	}
}

func TestTheGateLetsAServiceTokenManagerShortenAToken(t *testing.T) {
	if !middleware.RequiresServiceTokenManager(http.MethodPost, "/api/auth/tokens/abc123/expire") {
		t.Error("shortening a token is a token-management call and must reach the handler for a manager")
	}
	if middleware.RequiresServiceTokenManager(http.MethodPost, "/api/auth/tokens/abc123/other") {
		t.Error("an unknown sub-route must not be admitted")
	}
}

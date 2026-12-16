package handler

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

const rotationDay = 24 * time.Hour

// storeServiceTokenWindow persists a capability token owned by the service principal
// with the given creation time and expiry, and returns its raw secret.
func (f *subsetFixture) storeServiceTokenWindow(name string, created time.Time, expires *time.Time) string {
	raw := testutil.FixtureToken(name)
	f.tokens.tokens[auth.HashToken(raw)] = &domain.AccessToken{
		TokenHash: auth.HashToken(raw), TokenPrefix: auth.TokenPrefix(raw),
		UserID: subsetServiceID, Name: name, Scopes: auth.ScopeRead,
		Permissions: []string{subsetCapability}, CreatedAt: &created, ExpiresAt: expires,
	}
	return raw
}

func (f *subsetFixture) rotateAsAdmin(target string) (int, map[string]interface{}) {
	session := f.authenticateAs("admin-login", auth.ScopeSession, "")
	w := doAuthRequest(f.router, http.MethodPost, routeTokens+"/"+auth.HashToken(target)+rotateSuffix, session, "")
	var resp map[string]interface{}
	_ = json.NewDecoder(w.Body).Decode(&resp)
	return w.Code, resp
}

// The 12-13 outage: a service token cut to a grace window was rotated again
// and the replacement inherited the short window.
func TestRotateToken_ServiceTokenGetsTheNormalLifetimeNotTheParents(t *testing.T) {
	f := newSubsetFixture(t, "platform_admin")
	f.addServicePrincipal()
	created := time.Now().Add(-time.Hour)
	cutShort := created.Add(6*rotationDay + 7*time.Hour)
	old := f.storeServiceTokenWindow("svc-short", created, &cutShort)

	code, resp := f.rotateAsAdmin(old)
	if code != http.StatusCreated {
		t.Fatalf("rotate: got %d %v", code, resp)
	}
	assertExpiresNear(t, resp["expiresAt"], time.Now().Add(auth.DefaultServiceTokenLifetime))
}

func TestRotateToken_ServiceTokenWithALongerWindowKeepsIt(t *testing.T) {
	f := newSubsetFixture(t, "platform_admin")
	f.addServicePrincipal()
	created := time.Now().Add(-time.Hour)
	long := created.Add(300 * rotationDay)
	old := f.storeServiceTokenWindow("svc-long", created, &long)

	_, resp := f.rotateAsAdmin(old)
	assertExpiresNear(t, resp["expiresAt"], time.Now().Add(300*rotationDay))
}

// Control: a person's token keeps its own window, as before.
func TestRotateToken_PersonalTokenKeepsItsOwnShortWindow(t *testing.T) {
	f := newTokenFixture(t)
	expires := time.Now().Add(6 * rotationDay)
	old := f.mint(nameCI, tokenUser, scopesReadWrite, &expires)

	code, resp := rotate(f, old, old, `{}`)
	if code != http.StatusCreated {
		t.Fatalf("rotate: got %d %v", code, resp)
	}
	assertExpiresNear(t, resp["expiresAt"], time.Now().Add(6*rotationDay))
}

func TestRotateToken_RefusesAnExpiredToken(t *testing.T) {
	f := newSubsetFixture(t, "platform_admin")
	f.addServicePrincipal()
	created := time.Now().Add(-10 * rotationDay)
	gone := time.Now().Add(-time.Hour)
	old := f.storeServiceTokenWindow("svc-dead", created, &gone)
	before := len(f.tokens.tokens)

	code, resp := f.rotateAsAdmin(old)
	if code != http.StatusConflict {
		t.Fatalf("rotating an expired token: got %d %v, want 409", code, resp)
	}
	if msg, _ := resp["error"].(string); msg == "" {
		t.Error("the refusal must say why")
	}
	if len(f.tokens.tokens) != before+1 { // +1: the admin session the helper stores
		t.Errorf("a refused rotation minted a token: %d rows, was %d", len(f.tokens.tokens), before+1)
	}
}

// Control: the same token one hour before it expires still rotates.
func TestRotateToken_ATokenThatHasNotExpiredStillRotates(t *testing.T) {
	f := newSubsetFixture(t, "platform_admin")
	f.addServicePrincipal()
	created := time.Now().Add(-10 * rotationDay)
	soon := time.Now().Add(time.Hour)
	old := f.storeServiceTokenWindow("svc-live", created, &soon)

	if code, resp := f.rotateAsAdmin(old); code != http.StatusCreated {
		t.Fatalf("rotate: got %d %v", code, resp)
	}
}

// The rotation job picks the newest token; the listing has to say which that is.
func TestServiceTokenViews_CarryCreatedAt(t *testing.T) {
	created := time.Date(2026, 12, 13, 3, 17, 0, 0, time.UTC)
	views := serviceTokenViews([]*domain.AccessToken{{TokenHash: "h", CreatedAt: &created}})
	raw, _ := json.Marshal(views[0])
	var got map[string]interface{}
	_ = json.Unmarshal(raw, &got)
	if got["createdAt"] != "2026-12-13T03:17:00Z" {
		t.Errorf("createdAt: got %v", got["createdAt"])
	}
}

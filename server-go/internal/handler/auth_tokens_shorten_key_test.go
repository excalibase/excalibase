package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ShortenAccessKey is the fake's version of the Postgres store's one conditional update: the expiry only moves
// earlier, and a revoked or unknown key is refused.
func (s keyStore) ShortenAccessKey(_ context.Context, keyID string, until time.Time) (*time.Time, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, tok := range s.tokens {
		if tok.KeyID != keyID {
			continue
		}
		if tok.IsRevoked() {
			return nil, false, storage.ErrAccessKeyGone
		}
		if tok.ExpiresAt == nil || tok.ExpiresAt.After(until) {
			tok.ExpiresAt = &until
			return &until, true, nil
		}
		return tok.ExpiresAt, false, nil
	}
	return nil, false, storage.ErrAccessKeyGone
}

func (f *keyFixture) shorten(t *testing.T, keyID, body string) (int, map[string]interface{}) {
	t.Helper()
	w := doAuthRequest(f.r, "POST", routeTokens+"/"+keyID+shortenSuffix, f.session, body)
	if w.Code != http.StatusOK {
		return w.Code, nil
	}
	return w.Code, decodeBody(t, w.Body.String())
}

func (f *keyFixture) expiryOfKey(keyID string) *time.Time { return f.ts.tokens[keyID].ExpiresAt }

// Bug 26: an access key could not be expired early. It can now, and only ever sooner.
func TestShortenAccessKey_EndsTheKeySoonerAndItStopsWorkingThen(t *testing.T) {
	f := newKeyFixture(t, true)
	made := f.create(t, bodyCreateCI)
	keyID, raw := made[fieldAccessKeyID].(string), made[fieldToken].(string)

	code, resp := f.shorten(t, keyID, `{"expiresInSeconds":60}`)
	if code != http.StatusOK || resp["changed"] != true {
		t.Fatalf("shorten: %d %v", code, resp)
	}
	assertExpiresNear(t, resp["expiresAt"], time.Now().Add(60*time.Second))
	if got := f.expiryOfKey(keyID); got == nil || time.Until(*got) > 61*time.Second {
		t.Fatalf("the key's expiry is %v, want about a minute", got)
	}
	// Not revoked: it still works inside the window, and the row is kept.
	if w := doAuthRequest(f.r, "GET", routeAuthMe, raw, bodyEmpty); w.Code != http.StatusOK {
		t.Fatalf("the key must work until its new end: %d", w.Code)
	}
	if f.ts.tokens[keyID].IsRevoked() {
		t.Fatal("shortening revoked the key")
	}
	// Past the new end it no longer authenticates.
	past := time.Now().Add(-time.Second)
	f.ts.tokens[keyID].ExpiresAt = &past
	if w := doAuthRequest(f.r, "GET", routeAuthMe, raw, bodyEmpty); w.Code != http.StatusUnauthorized {
		t.Fatalf("an ended key must be refused: %d", w.Code)
	}
}

func TestShortenAccessKey_NeverLengthens(t *testing.T) {
	f := newKeyFixture(t, true)
	keyID := f.create(t, bodyCreateCI)[fieldAccessKeyID].(string)
	soon := time.Now().Add(30 * time.Minute)
	f.ts.tokens[keyID].ExpiresAt = &soon

	code, resp := f.shorten(t, keyID, `{"expiresInSeconds":7200}`)
	if code != http.StatusOK || resp["changed"] == true {
		t.Fatalf("a longer window: %d %v, want 200 with nothing changed", code, resp)
	}
	if got := f.expiryOfKey(keyID); got == nil || !got.Equal(soon) {
		t.Fatalf("the expiry moved from %v to %v: it must never be extended", soon, got)
	}
}

// An access key may be cut to any shorter life, not only to the two-hour window the rotation job uses.
func TestShortenAccessKey_AnyShorterLifeUpToTheKeyLifetimeCap(t *testing.T) {
	f := newKeyFixture(t, true)
	keyID := f.create(t, bodyCreateCI)[fieldAccessKeyID].(string)
	week := 7 * 24 * 3600
	if code, resp := f.shorten(t, keyID, `{"expiresInSeconds":604800}`); code != http.StatusOK || resp["changed"] != true {
		t.Fatalf("shorten to a week: %d %v", code, resp)
	}
	if got := f.expiryOfKey(keyID); got == nil || time.Until(*got) > time.Duration(week)*time.Second {
		t.Fatalf("expiry %v, want within a week", got)
	}
	for _, body := range []string{`{"expiresInSeconds":0}`, `{"expiresInSeconds":-5}`, `{"expiresInSeconds":31622401}`, `{}`, `nonsense`} {
		if code, _ := f.shorten(t, keyID, body); code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", body, code)
		}
	}
}

func TestShortenAccessKey_RefusesWhatItShouldNot(t *testing.T) {
	f := newKeyFixture(t, true)
	keyID := f.create(t, bodyCreateCI)[fieldAccessKeyID].(string)

	gone := time.Now().Add(-time.Hour)
	f.ts.tokens["EXCKGONE"] = &domain.AccessToken{TokenHash: "EXCKGONE", KeyID: "EXCKGONE", UserID: tokenUser, SecretHash: "x",
		Status: domain.TokenStatusActive, ExpiresAt: &gone}
	if code, _ := f.shorten(t, "EXCKGONE", `{"expiresInSeconds":60}`); code != http.StatusConflict {
		t.Errorf("an expired key: %d, want 409", code)
	}
	f.ts.tokens["EXCKREV"] = &domain.AccessToken{TokenHash: "EXCKREV", KeyID: "EXCKREV", UserID: tokenUser, SecretHash: "x", Status: domain.TokenStatusRevoked}
	if code, _ := f.shorten(t, "EXCKREV", `{"expiresInSeconds":60}`); code != http.StatusNotFound {
		t.Errorf("a revoked key: %d, want 404", code)
	}
	later := time.Now().Add(24 * time.Hour)
	f.ts.tokens["EXCKOTHER"] = &domain.AccessToken{TokenHash: "EXCKOTHER", KeyID: "EXCKOTHER", UserID: "someone-else", SecretHash: "x",
		Status: domain.TokenStatusActive, ExpiresAt: &later}
	if code, _ := f.shorten(t, "EXCKOTHER", `{"expiresInSeconds":60}`); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Errorf("another person's key: %d, want 403 or 404", code)
	}
	if got := f.expiryOfKey("EXCKOTHER"); got == nil || !got.Equal(later) {
		t.Errorf("another person's key changed: %v", got)
	}
	if code, _ := f.shorten(t, keyID, `{"expiresInSeconds":60}`); code != http.StatusOK {
		t.Errorf("control: the caller's own live key: %d, want 200", code)
	}
}

func TestShortenAccessKey_AStoreWithoutItIsSaidSo(t *testing.T) {
	f := newKeyFixtureOver(t, true, func(store keyStore) storage.TokenStore { return storeWithoutShorten{store, store} })
	f.seedActiveKeys(t, 1)
	keyID := activeKeyIDs(f)[0]
	code, _ := f.shorten(t, keyID, `{"expiresInSeconds":60}`)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503 rather than a silent success", code)
	}
	if got := f.expiryOfKey(keyID); got == nil || time.Until(*got) < time.Hour {
		t.Fatalf("a refused shortening changed the key: %v", got)
	}
}

// storeWithoutShorten hands the handler a store that serves access keys but cannot end one sooner.
type storeWithoutShorten struct {
	storage.TokenStore
	storage.AccessKeyStore
}

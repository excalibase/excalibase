package handler

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// CreateAccessKeyCapped is the fake's version of the Postgres store's capped insert.
func (s keyStore) CreateAccessKeyCapped(_ context.Context, token *domain.AccessToken, maxActive int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	held, now := 0, time.Now()
	for _, existing := range s.tokens {
		if existing.UserID == token.UserID && existing.CountsAgainstKeyCap(now) {
			held++
		}
	}
	if held >= maxActive {
		return storage.ErrAccessKeyLimit
	}
	s.tokens[token.TokenHash] = token
	return nil
}

func (f *keyFixture) seedActiveKeys(t *testing.T, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		key, err := auth.GenerateAccessKey()
		if err != nil {
			t.Fatal(err)
		}
		expires := time.Now().Add(time.Hour)
		f.ts.tokens[key.KeyID] = &domain.AccessToken{
			TokenHash: key.KeyID, TokenPrefix: key.KeyID, KeyID: key.KeyID, UserID: tokenUser,
			SecretHash: auth.HashAccessKeySecret(key.Secret), Status: domain.TokenStatusActive, ExpiresAt: &expires,
		}
	}
}

func activeKeyIDs(f *keyFixture) []string {
	ids := []string{}
	for id, tok := range f.ts.tokens {
		if tok.CountsAgainstKeyCap(time.Now()) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func TestThirdActiveKeyIsRefused(t *testing.T) {
	f := newKeyFixture(t, true)
	f.create(t, bodyCreateCI)
	f.create(t, bodyCreateCI)
	w := doAuthRequest(f.r, "POST", routeTokens+"/", f.session, bodyCreateCI)
	if w.Code != http.StatusConflict {
		t.Fatalf("third key: "+statusFmt, w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "revoke") {
		t.Fatalf("the refusal does not say what to do: %s", w.Body.String())
	}
	if held := len(activeKeyIDs(f)); held != domain.MaxActiveAccessKeys {
		t.Fatalf("%d keys stored after the refused create, want %d", held, domain.MaxActiveAccessKeys)
	}
}

func TestRevokedKeyFreesASlot(t *testing.T) {
	f := newKeyFixture(t, true)
	first := f.create(t, bodyCreateCI)
	f.create(t, bodyCreateCI)
	if w := doAuthRequest(f.r, "POST", routeTokens+"/", f.session, bodyCreateCI); w.Code != http.StatusConflict {
		t.Fatalf("at the cap: "+statusFmt, w.Code, w.Body.String())
	}
	if w := doAuthRequest(f.r, "DELETE", routeTokens+"/"+first[fieldAccessKeyID].(string), f.session, bodyEmpty); w.Code != http.StatusOK {
		t.Fatalf("revoke: "+statusFmt, w.Code, w.Body.String())
	}
	f.create(t, bodyCreateCI)
}

func TestKeyCapIsOffWithTheFlag(t *testing.T) {
	f := newKeyFixture(t, false)
	for i := 0; i < domain.MaxActiveAccessKeys+3; i++ {
		f.create(t, bodyCreateCI)
	}
}

func TestLegacyTokensDoNotSpendKeySlots(t *testing.T) {
	f := newKeyFixture(t, true)
	now := time.Now()
	for _, name := range []string{"a", "b", "c"} {
		raw := "excb_" + name
		f.ts.tokens[auth.HashToken(raw)] = &domain.AccessToken{TokenHash: auth.HashToken(raw), UserID: tokenUser, Name: name, CreatedAt: &now}
	}
	f.create(t, bodyCreateCI)
	f.create(t, bodyCreateCI)
}

func TestHolderOverTheCapKeepsKeysAndCannotCreateMore(t *testing.T) {
	f := newKeyFixture(t, true)
	f.seedActiveKeys(t, 4)
	if w := doAuthRequest(f.r, "POST", routeTokens+"/", f.session, bodyCreateCI); w.Code != http.StatusConflict {
		t.Fatalf("create over the cap: "+statusFmt, w.Code, w.Body.String())
	}
	if w := doAuthRequest(f.r, "GET", routeTokens+"/", f.session, bodyEmpty); w.Code != http.StatusOK || strings.Count(w.Body.String(), auth.AccessKeyPrefix) < 4 {
		t.Fatalf("existing keys must stay listed: "+statusFmt, w.Code, w.Body.String())
	}
	keyID := activeKeyIDs(f)[0]
	if w := doAuthRequest(f.r, "POST", routeTokens+"/"+keyID+rotateSuffix, f.session, bodyEmpty); w.Code != http.StatusCreated {
		t.Fatalf("an existing key must still rotate: "+statusFmt, w.Code, w.Body.String())
	}
	if w := doAuthRequest(f.r, "DELETE", routeTokens+"/"+activeKeyIDs(f)[1], f.session, bodyEmpty); w.Code != http.StatusOK {
		t.Fatalf("an existing key must still be revoked: "+statusFmt, w.Code, w.Body.String())
	}
}

func TestRotationWithGraceNeedsNoFreeSlot(t *testing.T) {
	f := newKeyFixture(t, true)
	first := f.create(t, bodyCreateCI)
	f.create(t, bodyCreateCI)
	w := doAuthRequest(f.r, "POST", routeTokens+"/"+first[fieldAccessKeyID].(string)+rotateSuffix, f.session, `{"graceSeconds":60}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("rotate at the cap: "+statusFmt, w.Code, w.Body.String())
	}
}

func TestPolicyKeyCannotMintRotateOrRevoke(t *testing.T) {
	f := newKeyFixture(t, true)
	narrowed, victim := f.create(t, bodyCreateCI), f.create(t, bodyCreateCI)
	f.ts.tokens[narrowed[fieldAccessKeyID].(string)].PolicyRef = "policy-1"
	bearer, victimID := narrowed[fieldToken].(string), victim[fieldAccessKeyID].(string)
	for name, call := range map[string]func() int{
		"mint": func() int { return doAuthRequest(f.r, "POST", routeTokens+"/", bearer, bodyCreateCI).Code },
		"rotate": func() int {
			return doAuthRequest(f.r, "POST", routeTokens+"/"+victimID+rotateSuffix, bearer, bodyEmpty).Code
		},
		"revoke": func() int { return doAuthRequest(f.r, "DELETE", routeTokens+"/"+victimID, bearer, bodyEmpty).Code },
	} {
		if code := call(); code != http.StatusForbidden {
			t.Errorf("%s by a policy key answered %d, want 403", name, code)
		}
	}
}

func TestRestrictToCallerTokenRefusesAPolicyKey(t *testing.T) {
	caller := &domain.AccessToken{KeyID: "EXCKA", PolicyRef: "policy-1"}
	if refused := restrictToCallerToken(caller, "", ""); refused == nil || refused.status != http.StatusForbidden {
		t.Fatalf("refusal = %+v, want 403", refused)
	}
}

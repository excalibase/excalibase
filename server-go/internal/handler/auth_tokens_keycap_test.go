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
		expires := time.Now().Add(24 * time.Hour)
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

func (f *keyFixture) rotate(keyID, body string) int {
	return doAuthRequest(f.r, "POST", routeTokens+"/"+keyID+rotateSuffix, f.session, body).Code
}

func TestExpiredKeyCannotBeRotated(t *testing.T) {
	f := newKeyFixture(t, true)
	f.seedActiveKeys(t, 2)
	expiredAt := time.Now().Add(-time.Hour)
	createdAt := expiredAt.Add(-365 * 24 * time.Hour)
	f.ts.tokens["EXCKEXPIRED"] = &domain.AccessToken{
		TokenHash: "EXCKEXPIRED", KeyID: "EXCKEXPIRED", UserID: tokenUser, SecretHash: "x",
		Status: domain.TokenStatusActive, CreatedAt: &createdAt, ExpiresAt: &expiredAt,
	}
	before := len(f.ts.tokens)
	for _, body := range []string{bodyEmpty, `{"graceSeconds":60}`} {
		if code := f.rotate("EXCKEXPIRED", body); code != http.StatusNotFound {
			t.Fatalf("rotating an expired key answered %d, want 404", code)
		}
	}
	if len(f.ts.tokens) != before {
		t.Fatalf("a refused rotation stored a key: %d rows, was %d", len(f.ts.tokens), before)
	}
}

func TestChainedGraceRotationsStayWithinOneExtraKey(t *testing.T) {
	f := newKeyFixture(t, true)
	first := f.create(t, bodyCreateCI)
	f.create(t, bodyCreateCI)
	rotated := doAuthRequest(f.r, "POST", routeTokens+"/"+first[fieldAccessKeyID].(string)+rotateSuffix, f.session, `{"graceSeconds":3600}`)
	if rotated.Code != http.StatusCreated {
		t.Fatalf("first grace rotation: "+statusFmt, rotated.Code, rotated.Body.String())
	}
	chained := decodeBody(t, rotated.Body.String())[fieldAccessKeyID].(string)
	if held := len(activeKeyIDs(f)); held != domain.MaxActiveAccessKeys+1 {
		t.Fatalf("%d active keys during the grace window, want %d", held, domain.MaxActiveAccessKeys+1)
	}
	w := doAuthRequest(f.r, "POST", routeTokens+"/"+chained+rotateSuffix, f.session, `{"graceSeconds":3600}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "grace") {
		t.Fatalf("chained grace rotation: "+statusFmt+", want 409 naming the grace", w.Code, w.Body.String())
	}
	if held := len(activeKeyIDs(f)); held != domain.MaxActiveAccessKeys+1 {
		t.Fatalf("a refused rotation changed the count to %d", held)
	}
	if code := f.rotate(chained, bodyEmpty); code != http.StatusCreated {
		t.Fatalf("rotation with no grace must stay allowed, answered %d", code)
	}
}

func TestOverCapHolderRotatesOnlyWithoutGrace(t *testing.T) {
	f := newKeyFixture(t, true)
	f.seedActiveKeys(t, 4)
	ids := activeKeyIDs(f)
	if code := f.rotate(ids[0], `{"graceSeconds":60}`); code != http.StatusConflict {
		t.Fatalf("over the cap with grace answered %d, want 409", code)
	}
	if held := len(activeKeyIDs(f)); held != 4 {
		t.Fatalf("a refused rotation changed the count to %d", held)
	}
	if code := f.rotate(ids[0], bodyEmpty); code != http.StatusCreated {
		t.Fatalf("over the cap without grace answered %d, want 201", code)
	}
	if held := len(activeKeyIDs(f)); held != 4 {
		t.Fatalf("rotation without grace changed the count to %d", held)
	}
}

// RotateAccessKey is the fake's version of the Postgres store's rotation.
func (s keyStore) RotateAccessKey(_ context.Context, oldKeyID string, fresh *domain.AccessToken, grace time.Duration, maxActive int) (*time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, held := time.Now(), 0
	var old *domain.AccessToken
	for _, existing := range s.tokens {
		if existing.UserID == fresh.UserID && existing.CountsAgainstKeyCap(now) {
			held++
		}
		if existing.KeyID == oldKeyID {
			old = existing
		}
	}
	if old == nil || old.UserID != fresh.UserID || !old.CountsAgainstKeyCap(now) {
		return nil, storage.ErrAccessKeyNotRotatable
	}
	if old.EndsWithinGrace(now) {
		return nil, storage.ErrAccessKeyEnding
	}
	var until *time.Time
	switch {
	case grace <= 0:
		old.Status = domain.TokenStatusRevoked
	case held > maxActive:
		return nil, storage.ErrAccessKeyLimit
	default:
		end := now.Add(grace)
		old.ExpiresAt, until = &end, &end
	}
	s.tokens[fresh.TokenHash] = fresh
	return until, nil
}

func TestReRotatingTheOldKeyInItsGraceWindowIsRefused(t *testing.T) {
	f := newKeyFixture(t, true)
	first := f.create(t, bodyCreateCI)[fieldAccessKeyID].(string)
	f.create(t, bodyCreateCI)
	if code := f.rotate(first, `{"graceSeconds":3600}`); code != http.StatusCreated {
		t.Fatalf("grace rotation answered %d", code)
	}
	for _, body := range []string{bodyEmpty, `{"graceSeconds":60}`} {
		w := doAuthRequest(f.r, "POST", routeTokens+"/"+first+rotateSuffix, f.session, body)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "about to expire") {
			t.Fatalf("re-rotating the old key: "+statusFmt+", want 409 about to expire", w.Code, w.Body.String())
		}
	}
	if held := len(activeKeyIDs(f)); held != domain.MaxActiveAccessKeys+1 {
		t.Fatalf("%d active keys, want %d", held, domain.MaxActiveAccessKeys+1)
	}
}

func TestKeyRotatabilityFollowsItsRemainingLife(t *testing.T) {
	f := newKeyFixture(t, true)
	soon, later := time.Now().Add(domain.MaxRotationGrace/2), time.Now().Add(domain.MaxRotationGrace*2)
	cases := map[string]struct {
		expires *time.Time
		want    int
	}{"ends within the longest grace": {&soon, http.StatusConflict}, "ends later": {&later, http.StatusCreated}, "never ends": {nil, http.StatusCreated}}
	for name, c := range cases {
		id := "EXCK" + strings.ReplaceAll(strings.ToUpper(name), " ", "")
		f.ts.tokens[id] = &domain.AccessToken{TokenHash: id, KeyID: id, UserID: tokenUser, SecretHash: "x", Status: domain.TokenStatusActive, ExpiresAt: c.expires}
		if code := f.rotate(id, bodyEmpty); code != c.want {
			t.Errorf("%s: answered %d, want %d", name, code, c.want)
		}
	}
}

func TestFlagOffAccessKeyRotationKeepsTheCap(t *testing.T) {
	f := newKeyFixture(t, false)
	f.seedActiveKeys(t, 4)
	ids := activeKeyIDs(f)
	if code := f.rotate(ids[0], `{"graceSeconds":60}`); code != http.StatusConflict {
		t.Fatalf("flag off, over the cap, with grace answered %d, want 409", code)
	}
	if held := len(activeKeyIDs(f)); held != 4 {
		t.Fatalf("the rotation changed the count to %d", held)
	}
}

type storeWithoutRotation struct {
	storage.TokenStore
	storage.AccessKeyStore
	storage.CappedAccessKeyStore
}

func TestFlagOffAccessKeyRotationNeedsAStoreThatCanCapIt(t *testing.T) {
	f := newKeyFixtureOver(t, false, func(s keyStore) storage.TokenStore { return storeWithoutRotation{s, s, s} })
	f.seedActiveKeys(t, 1)
	id := activeKeyIDs(f)[0]
	if code := f.rotate(id, bodyEmpty); code != http.StatusServiceUnavailable {
		t.Fatalf("answered %d, want 503", code)
	}
	if held := len(activeKeyIDs(f)); held != 1 || len(f.ts.tokens) != 2 {
		t.Fatalf("a refused rotation changed the keys: %d active, %d rows", held, len(f.ts.tokens))
	}
}

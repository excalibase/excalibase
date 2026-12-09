package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/go-chi/chi/v5"
)

const (
	fieldAccessKeyID   = "accessKeyId"
	fieldSecretKey     = "secretAccessKey"
	fieldToken         = "token"
	bodyCreateCI       = `{"name":"ci","scopes":["write"]}`
	bodyCreateNever    = `{"name":"ci","scopes":["write"],"expiresIn":"never"}`
	bodyEmpty          = ``
	fmtKeyField        = "response lacks %s: %s"
	keyOwnerSessionRaw = "session-owner"
)

// keyStore is a token store that also finds and revokes access keys, as the
// Postgres store does.
type keyStore struct{ *mockTokenStore }

func (s keyStore) FindByAccessKeyID(_ context.Context, id string) (*domain.AccessToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, tok := range s.tokens {
		if tok.KeyID == id {
			return tok, nil
		}
	}
	return nil, nil
}

func (s keyStore) RevokeAccessKey(_ context.Context, id string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, tok := range s.tokens {
		if tok.KeyID == id {
			tok.Status = domain.TokenStatusRevoked
		}
	}
	return nil
}

type keyStoreLookup struct {
	storeLookup
	keys keyStore
}

func (l *keyStoreLookup) FindByAccessKeyID(ctx context.Context, id string) (*domain.AccessToken, error) {
	return l.keys.FindByAccessKeyID(ctx, id)
}

type keyFixture struct {
	r       chi.Router
	ts      *mockTokenStore
	audit   *mockAudit
	session string
}

func newKeyFixture(t *testing.T, flagOn bool) *keyFixture {
	t.Helper()
	return newKeyFixtureOver(t, flagOn, func(store keyStore) storage.TokenStore { return store })
}

// newKeyFixtureOver lets a test hand the handler a store that does less than keyStore.
func newKeyFixtureOver(t *testing.T, flagOn bool, wrap func(keyStore) storage.TokenStore) *keyFixture {
	t.Helper()
	us, base, audit := newMockUserStore(), newMockTokenStore(), &mockAudit{}
	now := time.Now()
	us.users[tokenUser] = &domain.User{ID: tokenUser, Username: testutil.FixtureToken("alice"), Role: "user", Active: true, CreatedAt: &now}
	store := keyStore{base}
	h := NewAuthHandler(us, wrap(store))
	h.SetAuditLog(audit)
	if flagOn {
		h.SetAccessKeyFlags(features.NewStatic(features.AccessKeys))
	}
	session := testutil.FixtureToken(keyOwnerSessionRaw)
	base.tokens[auth.HashToken(session)] = &domain.AccessToken{
		TokenHash: auth.HashToken(session), TokenPrefix: auth.TokenPrefix(session), UserID: tokenUser, Name: "session", Scopes: auth.ScopeSession, CreatedAt: &now,
	}
	r := chi.NewRouter()
	r.Use(auth.ExtractAuth(&keyStoreLookup{storeLookup: storeLookup{us: us, ts: base}, keys: store}))
	r.Get(routeAuthMe, h.Me)
	r.With(auth.RequireAuth).Route(routeTokens, func(r chi.Router) {
		r.Get("/", h.ListTokens)
		r.Post("/", h.CreateToken)
		r.Delete("/{tokenHash}", h.RevokeToken)
		r.Post("/{tokenHash}"+rotateSuffix, h.RotateToken)
	})
	return &keyFixture{r: r, ts: base, audit: audit, session: session}
}

func (f *keyFixture) create(t *testing.T, body string) map[string]interface{} {
	t.Helper()
	w := doAuthRequest(f.r, "POST", routeTokens+"/", f.session, body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: "+statusFmt, w.Code, w.Body.String())
	}
	return decodeBody(t, w.Body.String())
}

func TestCreateToken_FlagOffStaysLegacy(t *testing.T) {
	f := newKeyFixture(t, false)
	resp := f.create(t, bodyCreateCI)
	if _, has := resp[fieldAccessKeyID]; has {
		t.Fatalf("flag off minted an access key: %v", resp)
	}
	if !strings.HasPrefix(resp[fieldToken].(string), "excb_") {
		t.Fatalf("token = %v", resp[fieldToken])
	}
}

func TestCreateToken_FlagOnMintsAnAccessKeyShownOnce(t *testing.T) {
	f := newKeyFixture(t, true)
	resp := f.create(t, bodyCreateCI)
	keyID, _ := resp[fieldAccessKeyID].(string)
	secret, _ := resp[fieldSecretKey].(string)
	if !strings.HasPrefix(keyID, auth.AccessKeyPrefix) || secret == "" {
		t.Fatalf(fmtKeyField, "accessKeyId and secretAccessKey", resp)
	}
	if resp[fieldToken] != keyID+"."+secret || resp["prefix"] != keyID {
		t.Fatalf("token %v prefix %v do not match id and secret", resp[fieldToken], resp["prefix"])
	}
	stored := f.ts.tokens[keyID]
	if stored == nil || stored.KeyID != keyID || stored.TokenHash != keyID {
		t.Fatalf("stored row = %+v", stored)
	}
	if !auth.VerifyAccessKeySecret(secret, stored.SecretHash) || strings.Contains(stored.SecretHash, secret) {
		t.Fatal("stored hash does not verify, or holds the secret")
	}
	if w := doAuthRequest(f.r, "GET", routeAuthMe, resp[fieldToken].(string), bodyEmpty); w.Code != http.StatusOK {
		t.Fatalf("the new key does not authenticate: %d", w.Code)
	}
	assertExpiresNear(t, resp["expiresAt"], time.Now().Add(auth.DefaultPATLifetime))
}

func TestCreateToken_AccessKeysMustExpire(t *testing.T) {
	f := newKeyFixture(t, true)
	w := doAuthRequest(f.r, "POST", routeTokens+"/", f.session, bodyCreateNever)
	if w.Code != http.StatusBadRequest {
		t.Fatalf(statusFmt, w.Code, w.Body.String())
	}
	legacy := newKeyFixture(t, false)
	if w := doAuthRequest(legacy.r, "POST", routeTokens+"/", legacy.session, bodyCreateNever); w.Code != http.StatusCreated {
		t.Fatalf("flag off must still allow never: "+statusFmt, w.Code, w.Body.String())
	}
}

func TestListTokens_ShowsKeyIDNeverTheSecret(t *testing.T) {
	f := newKeyFixture(t, true)
	resp := f.create(t, bodyCreateCI)
	w := doAuthRequest(f.r, "GET", routeTokens+"/", f.session, bodyEmpty)
	body := w.Body.String()
	if !strings.Contains(body, resp[fieldAccessKeyID].(string)) {
		t.Fatalf("list lacks the key id: %s", body)
	}
	if strings.Contains(body, resp[fieldSecretKey].(string)) || strings.Contains(body, f.ts.tokens[resp[fieldAccessKeyID].(string)].SecretHash) {
		t.Fatalf("list leaks secret material: %s", body)
	}
	if !strings.Contains(body, `"`+fieldAccessKeyID+`"`) {
		t.Fatalf("list does not name the access key field: %s", body)
	}
}

func TestListTokens_HidesRevokedKeys(t *testing.T) {
	f := newKeyFixture(t, true)
	resp := f.create(t, bodyCreateCI)
	f.ts.tokens[resp[fieldAccessKeyID].(string)].Status = domain.TokenStatusRevoked
	if body := doAuthRequest(f.r, "GET", routeTokens+"/", f.session, bodyEmpty).Body.String(); strings.Contains(body, resp[fieldAccessKeyID].(string)) {
		t.Fatalf("a revoked key is still listed: %s", body)
	}
}

func TestRevokeToken_AccessKeyIsMarkedNotDeletedAndStopsAtOnce(t *testing.T) {
	f := newKeyFixture(t, true)
	resp := f.create(t, bodyCreateCI)
	keyID, bearer := resp[fieldAccessKeyID].(string), resp[fieldToken].(string)
	if w := doAuthRequest(f.r, "DELETE", routeTokens+"/"+keyID, f.session, bodyEmpty); w.Code != http.StatusOK {
		t.Fatalf(statusFmt, w.Code, w.Body.String())
	}
	row := f.ts.tokens[keyID]
	if row == nil || !row.IsRevoked() {
		t.Fatalf("revoked key row = %+v, want kept and revoked", row)
	}
	if w := doAuthRequest(f.r, "GET", routeAuthMe, bearer, bodyEmpty); w.Code != http.StatusUnauthorized {
		t.Fatalf("a revoked key still authenticates: %d", w.Code)
	}
	last := f.audit.entries[len(f.audit.entries)-1]
	if last.Action != auditActionTokenRevoke || last.ResourceID != keyID {
		t.Fatalf("audit entry = %+v", last)
	}
}

func TestRotateToken_AccessKeyYieldsAnAccessKey(t *testing.T) {
	f := newKeyFixture(t, true)
	old := f.create(t, bodyCreateCI)
	w := doAuthRequest(f.r, "POST", routeTokens+"/"+old[fieldAccessKeyID].(string)+rotateSuffix, f.session, bodyEmpty)
	if w.Code != http.StatusCreated {
		t.Fatalf(statusFmt, w.Code, w.Body.String())
	}
	fresh := decodeBody(t, w.Body.String())
	if fresh[fieldAccessKeyID] == nil || fresh[fieldAccessKeyID] == old[fieldAccessKeyID] || fresh[fieldSecretKey] == nil {
		t.Fatalf("rotation response = %v", fresh)
	}
	if !f.ts.tokens[old[fieldAccessKeyID].(string)].IsRevoked() {
		t.Fatal("the old key survived a rotation without grace")
	}
	if w := doAuthRequest(f.r, "GET", routeAuthMe, fresh[fieldToken].(string), bodyEmpty); w.Code != http.StatusOK {
		t.Fatalf("rotated key does not authenticate: %d", w.Code)
	}
}

func TestRotateToken_LegacyTokenStaysLegacyEvenWithTheFlagOn(t *testing.T) {
	f := newKeyFixture(t, true)
	raw := testutil.FixtureToken("legacy-rotating")
	now := time.Now()
	f.ts.tokens[auth.HashToken(raw)] = &domain.AccessToken{
		TokenHash: auth.HashToken(raw), TokenPrefix: auth.TokenPrefix(raw), UserID: tokenUser, Name: "old", Scopes: scopesRead, CreatedAt: &now,
	}
	w := doAuthRequest(f.r, "POST", routeTokens+"/"+auth.HashToken(raw)+rotateSuffix, f.session, bodyEmpty)
	if w.Code != http.StatusCreated {
		t.Fatalf(statusFmt, w.Code, w.Body.String())
	}
	if resp := decodeBody(t, w.Body.String()); resp[fieldAccessKeyID] != nil || !strings.HasPrefix(resp[fieldToken].(string), "excb_") {
		t.Fatalf("legacy rotation changed format: %v", resp)
	}
}

func TestChooseCredential_ServiceTokensStayLegacyWithTheFlagOn(t *testing.T) {
	h := NewAuthHandler(newMockUserStore(), keyStore{newMockTokenStore()})
	h.SetAccessKeyFlags(features.NewStatic(features.AccessKeys))
	service := tokenSpec{userID: tokenUser, name: "svc", permissions: []string{"policies:read"}, lifetime: auth.PATLifetime{Never: true}}
	if err := h.chooseCredential(context.Background(), &service); err != nil || service.accessKey {
		t.Fatalf("service token chose an access key: %+v %v", service, err)
	}
	human := tokenSpec{userID: tokenUser, name: "ci", lifetime: auth.PATLifetime{Duration: time.Hour}}
	if err := h.chooseCredential(context.Background(), &human); err != nil || !human.accessKey {
		t.Fatalf("human token did not choose an access key: %+v %v", human, err)
	}
}

func TestCreateToken_AuditNeverHoldsTheSecret(t *testing.T) {
	f := newKeyFixture(t, true)
	resp := f.create(t, bodyCreateCI)
	for _, entry := range f.audit.entries {
		if strings.Contains(entry.Details, resp[fieldSecretKey].(string)) || strings.Contains(entry.ResourceID, resp[fieldSecretKey].(string)) {
			t.Fatalf("audit entry holds the secret: %+v", entry)
		}
	}
	if f.audit.entries[0].ResourceID != resp[fieldAccessKeyID] {
		t.Fatalf("audit resource id = %q, want the key id", f.audit.entries[0].ResourceID)
	}
}

func TestRevokedKey_CannotBeRotatedRevokedOrRevivedByID(t *testing.T) {
	f := newKeyFixture(t, true)
	key := f.create(t, bodyCreateCI)
	keyID := key[fieldAccessKeyID].(string)
	if w := doAuthRequest(f.r, "DELETE", routeTokens+"/"+keyID, f.session, bodyEmpty); w.Code != http.StatusOK {
		t.Fatalf(statusFmt, w.Code, w.Body.String())
	}
	before := len(f.ts.tokens)
	for name, call := range map[string][2]string{
		"rotate": {"POST", routeTokens + "/" + keyID + rotateSuffix},
		"revoke": {"DELETE", routeTokens + "/" + keyID},
	} {
		if w := doAuthRequest(f.r, call[0], call[1], f.session, bodyEmpty); w.Code != http.StatusNotFound {
			t.Errorf("%s of a revoked key answered %d, want 404", name, w.Code)
		}
	}
	if len(f.ts.tokens) != before {
		t.Fatal("a revoked key minted a successor")
	}
}

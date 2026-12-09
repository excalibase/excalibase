package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// sessionLookup is a TokenLookup with one legacy session and an access key table, counting its key reads.
type sessionLookup struct {
	*stubLookup
	accessKeys  int
	sessionHash string
}

func (l *sessionLookup) FindByAccessKeyID(context.Context, string) (*domain.AccessToken, error) {
	l.accessKeys++
	return nil, nil
}

func newSessionLookup(t *testing.T) (*sessionLookup, string) {
	t.Helper()
	raw := testutil.FixtureToken("sa-mixed-session")
	user := &domain.User{ID: "u-session", Active: true, Role: "user"}
	token := &domain.AccessToken{TokenHash: HashToken(raw), UserID: user.ID, Scopes: ScopeSession}
	return &sessionLookup{stubLookup: &stubLookup{token: token, user: user}, sessionHash: token.TokenHash}, raw
}

type seen struct {
	user      *domain.User
	token     *domain.AccessToken
	principal Principal
	has       bool
	reached   bool
}

func record(into *seen) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		into.reached = true
		into.user, into.token = GetUser(r.Context()), GetToken(r.Context())
		into.principal, into.has = GetServiceAccountPrincipal(r.Context())
		w.WriteHeader(http.StatusOK)
	})
}

func on(context.Context) bool  { return true }
func off(context.Context) bool { return false }

func serveSA(handler http.Handler, mutate func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	mutate(req)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func bearer(raw string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", testTokenBearer+raw) }
}

func TestServiceAccountKeyAuthenticates(t *testing.T) {
	accounts, key := newServiceAccountKeyFixture(t)
	var got seen
	chain := ExtractAuthWithServiceAccounts(&sessionLookup{stubLookup: &stubLookup{}}, nil, nil, accounts, on)(record(&got))
	rec := serveSA(chain, bearer(key.Raw))
	want := Principal{Kind: PrincipalServiceAccount, ID: "sa-1", OrgID: "org-1"}
	if rec.Code != http.StatusOK || !got.has || got.principal != want {
		t.Fatalf("code %d principal %+v (has %v), want %+v", rec.Code, got.principal, got.has, want)
	}
	if got.user != nil || got.token != nil {
		t.Fatalf("a service account carries a user %+v or a token %+v", got.user, got.token)
	}
}

func TestServiceAccountKeyWithTheFlagOffIsAnUnknownKey(t *testing.T) {
	accounts, key := newServiceAccountKeyFixture(t)
	lookup, _ := newSessionLookup(t)
	var got seen
	flagOff := ExtractAuthWithServiceAccounts(lookup, nil, nil, accounts, off)(RequireAuth(record(&got)))
	plain := ExtractAuthGuarded(lookup, nil)(RequireAuth(record(&seen{})))
	offRec := serveSA(flagOff, bearer(key.Raw))
	plainRec := serveSA(plain, bearer(key.Raw))
	if accounts.lookups != 0 {
		t.Fatalf("flag off read the service account table %d times", accounts.lookups)
	}
	if got.reached || offRec.Code != plainRec.Code || offRec.Body.String() != plainRec.Body.String() {
		t.Fatalf("flag off answered %d %q, an unknown key answers %d %q", offRec.Code, offRec.Body, plainRec.Code, plainRec.Body)
	}
}

func TestServiceAccountBadKeyIsRefusedLikeABadAccessKey(t *testing.T) {
	accounts, key := newServiceAccountKeyFixture(t)
	other, _ := GenerateServiceAccountKey()
	lookup, _ := newSessionLookup(t)
	chain := ExtractAuthWithServiceAccounts(lookup, nil, nil, accounts, on)(RequireAuth(okHandler()))
	badAccess, _ := GenerateAccessKey()
	want := serveSA(ExtractAuthGuarded(lookup, nil)(RequireAuth(okHandler())), bearer(badAccess.Raw))
	for name, raw := range map[string]string{
		"wrong secret": key.KeyID + "." + other.Secret,
		"unknown id":   other.Raw,
		"malformed":    ServiceAccountKeyPrefix + "garbage",
	} {
		rec := serveSA(chain, bearer(raw))
		if rec.Code != want.Code || rec.Body.String() != want.Body.String() {
			t.Errorf("%s: %d %q, a bad access key gets %d %q", name, rec.Code, rec.Body, want.Code, want.Body)
		}
	}
}

func TestServiceAccountKeyAndAccessKeyShareOneFailureBudget(t *testing.T) {
	accounts, _ := newServiceAccountKeyFixture(t)
	lookup, _ := newSessionLookup(t)
	guard := NewKeyFailureGuard(ratelimit.NewMemory(), 2, time.Minute)
	chain := ExtractAuthWithServiceAccounts(lookup, guard, nil, accounts, on)(RequireAuth(okHandler()))
	badSA, _ := GenerateServiceAccountKey()
	badAccess, _ := GenerateAccessKey()
	setAddr := func(r *http.Request) { r.RemoteAddr = "203.0.113.9:1234" }
	both := func(raw string) func(*http.Request) {
		return func(r *http.Request) { setAddr(r); bearer(raw)(r) }
	}
	if rec := serveSA(chain, both(badSA.Raw)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("first failure: %d", rec.Code)
	}
	if rec := serveSA(chain, both(badAccess.Raw)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("second failure: %d", rec.Code)
	}
	for _, raw := range []string{badSA.Raw, badAccess.Raw} {
		rec := serveSA(chain, both(raw))
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("one budget, spent: %d %q", rec.Code, rec.Body)
		}
	}
}

func TestServiceAccountKeyThatVerifiesSpendsNothing(t *testing.T) {
	accounts, key := newServiceAccountKeyFixture(t)
	guard := &countingGuard{}
	chain := ExtractAuthWithServiceAccounts(&sessionLookup{stubLookup: &stubLookup{}}, guard, nil, accounts, on)(record(&seen{}))
	for i := 0; i < 3; i++ {
		serveSA(chain, bearer(key.Raw))
	}
	if guard.spent != 0 {
		t.Fatalf("a valid key spent %d failures", guard.spent)
	}
}

func TestServiceAccountKeyStandingIsAnsweredLikeAnAccessKeys(t *testing.T) {
	cases := map[string]struct {
		spoil func(*domain.ServiceAccountKey)
		code  int
		body  string
	}{
		"expired":  {func(k *domain.ServiceAccountKey) { k.ExpiresAt = time.Now().Add(-time.Minute) }, 401, `{"code":"token_expired","error":"token expired"}`},
		"disabled": {func(k *domain.ServiceAccountKey) { k.AccountDisabled = true }, 401, `{"error":"authentication required"}`},
		"org":      {func(k *domain.ServiceAccountKey) { k.OrgSuspended = true }, 401, `{"error":"authentication required"}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			accounts, key := newServiceAccountKeyFixture(t)
			tc.spoil(accounts.keys[key.KeyID])
			guard := &countingGuard{}
			chain := ExtractAuthWithServiceAccounts(&sessionLookup{stubLookup: &stubLookup{}}, guard, nil, accounts, on)(RequireAuth(okHandler()))
			rec := serveSA(chain, bearer(key.Raw))
			if rec.Code != tc.code || trimmed(rec) != tc.body || guard.spent != 0 {
				t.Fatalf("%d %q, %d failures spent; want %d %q and none", rec.Code, trimmed(rec), guard.spent, tc.code, tc.body)
			}
		})
	}
}

func TestServiceAccountKeyLookupOutageAnswers503(t *testing.T) {
	accounts, key := newServiceAccountKeyFixture(t)
	accounts.err = storage.ErrPoolBusy
	chain := ExtractAuthWithServiceAccounts(&sessionLookup{stubLookup: &stubLookup{}}, &countingGuard{}, nil, accounts, on)(RequireAuth(okHandler()))
	if rec := serveSA(chain, bearer(key.Raw)); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("outage answered %d", rec.Code)
	}
}

func TestServiceAccountKeyIsNeverReadAsAnAccessKeyOrALegacyToken(t *testing.T) {
	accounts, key := newServiceAccountKeyFixture(t)
	lookup, _ := newSessionLookup(t)
	serveSA(ExtractAuthWithServiceAccounts(lookup, nil, nil, accounts, on)(record(&seen{})), bearer(key.Raw))
	if lookup.accessKeys != 0 {
		t.Fatal("a service account key was looked up as an access key")
	}
	accounts.lookups = 0
	access, _ := GenerateAccessKey()
	serveSA(ExtractAuthWithServiceAccounts(lookup, nil, nil, accounts, on)(record(&seen{})), bearer(access.Raw))
	if accounts.lookups != 0 {
		t.Fatal("an access key was looked up as a service account key")
	}
}

func TestMixedCredentialsTheAuthorizationHeaderIsTheOnlyOneRead(t *testing.T) {
	accounts, key := newServiceAccountKeyFixture(t)
	lookup, session := newSessionLookup(t)
	cookie := func(value string) func(*http.Request) {
		return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: SessionCookieName, Value: value}) }
	}
	both := func(fns ...func(*http.Request)) func(*http.Request) {
		return func(r *http.Request) {
			for _, fn := range fns {
				fn(r)
			}
		}
	}
	cases := map[string]struct {
		mutate    func(*http.Request)
		wantUser  bool
		wantPrinc bool
	}{
		"session cookie and a service account header: the header alone": {both(cookie(session), bearer(key.Raw)), false, true},
		"session in the header, service account key in the cookie":      {both(bearer(session), cookie(key.Raw)), true, false},
		"service account key only in the cookie is no credential":       {cookie(key.Raw), false, false},
		"bad service account header, good session cookie: no fallback":  {both(cookie(session), bearer(ServiceAccountKeyPrefix+"x")), false, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var got seen
			chain := ExtractAuthWithServiceAccounts(lookup, nil, nil, accounts, on)(record(&got))
			serveSA(chain, tc.mutate)
			if (got.user != nil) != tc.wantUser || got.has != tc.wantPrinc {
				t.Fatalf("user %+v principal %+v (has %v); want user %v principal %v", got.user, got.principal, got.has, tc.wantUser, tc.wantPrinc)
			}
			if got.user != nil && got.has {
				t.Fatal("a request carries both a user and a service account")
			}
		})
	}
}

func TestPrincipalOfAUserIsDerivedFromTheUserAndNeverStored(t *testing.T) {
	ctx := SetUser(context.Background(), &domain.User{ID: "u1"})
	principal, ok := GetPrincipal(ctx)
	if !ok || principal != (Principal{Kind: PrincipalUser, ID: "u1"}) {
		t.Fatalf("principal %+v", principal)
	}
	if _, ok := GetServiceAccountPrincipal(ctx); ok {
		t.Fatal("a user reads as a service account")
	}
	if _, ok := GetPrincipal(context.Background()); ok {
		t.Fatal("an anonymous request has a principal")
	}
}

func trimmed(rec *httptest.ResponseRecorder) string { return strings.TrimSpace(rec.Body.String()) }

func TestServiceAccountKeyWithoutAnAccountIDIsNoPrincipal(t *testing.T) {
	accounts, key := newServiceAccountKeyFixture(t)
	accounts.keys[key.KeyID].ServiceAccountID = ""
	var got seen
	serveSA(ExtractAuthWithServiceAccounts(&sessionLookup{stubLookup: &stubLookup{}}, nil, nil, accounts, on)(record(&got)), bearer(key.Raw))
	if got.has {
		t.Fatalf("principal %+v with no account id", got.principal)
	}
}

type failedKeys struct{ records []string }

func (f *failedKeys) Record(_ context.Context, keyID, _ string, known bool) {
	f.records = append(f.records, keyID+map[bool]string{true: " known", false: " unknown"}[known])
}

func TestARefusedServiceAccountKeyIsAuditedLikeAnAccessKey(t *testing.T) {
	accounts, key := newServiceAccountKeyFixture(t)
	other, err := GenerateServiceAccountKey()
	if err != nil {
		t.Fatal(err)
	}
	audit := &failedKeys{}
	chain := ExtractAuthWithServiceAccounts(&sessionLookup{stubLookup: &stubLookup{}}, nil, audit, accounts, on)(record(&seen{}))
	serveSA(chain, bearer(key.KeyID+"."+other.Secret))
	serveSA(chain, bearer(other.Raw))
	serveSA(chain, bearer(key.Raw))
	want := []string{key.KeyID + " known", other.KeyID + " unknown"}
	if strings.Join(audit.records, ",") != strings.Join(want, ",") {
		t.Fatalf("audited %v, want %v", audit.records, want)
	}
}

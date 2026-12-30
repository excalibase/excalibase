package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// keyLookup is a TokenLookup that also finds access keys by ID.
type keyLookup struct {
	keys    map[string]*domain.AccessToken
	user    *domain.User
	lookups int
	touched []string
	err     error
}

func (k *keyLookup) FindByTokenHash(context.Context, string) (*domain.AccessToken, error) {
	return nil, nil
}

func (k *keyLookup) FindByAccessKeyID(_ context.Context, id string) (*domain.AccessToken, error) {
	k.lookups++
	if k.err != nil {
		return nil, k.err
	}
	return k.keys[id], nil
}

func (k *keyLookup) FindUserByID(_ context.Context, id string) (*domain.User, error) {
	if k.user != nil && k.user.ID == id {
		return k.user, nil
	}
	return nil, nil
}

func (k *keyLookup) TouchTokenLastUsed(_ context.Context, hash string, _ time.Time) error {
	k.touched = append(k.touched, hash)
	return nil
}

func newKeyFixture(t *testing.T) (*keyLookup, AccessKey) {
	t.Helper()
	key, err := GenerateAccessKey()
	if err != nil {
		t.Fatal(err)
	}
	lookup := &keyLookup{
		keys: map[string]*domain.AccessToken{key.KeyID: {
			TokenHash: key.KeyID, TokenPrefix: key.KeyID, KeyID: key.KeyID, UserID: "u1",
			SecretHash: HashAccessKeySecret(key.Secret), Status: domain.TokenStatusActive,
		}},
		user: &domain.User{ID: "u1", Active: true, Role: "user"},
	}
	return lookup, key
}

func serveWithKey(lookup TokenLookup, guard FailureGuard, raw string) *httptest.ResponseRecorder {
	h := ExtractAuthGuarded(lookup, guard)(RequireAuth(okHandler()))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", testTokenBearer+raw)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAccessKey_ValidKeyAuthenticates(t *testing.T) {
	lookup, key := newKeyFixture(t)
	var got *domain.AccessToken
	h := ExtractAuthGuarded(lookup, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = GetToken(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", testTokenBearer+key.Raw)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got == nil || got.KeyID != key.KeyID || rec.Code != http.StatusOK {
		t.Fatalf("key did not authenticate: token %+v code %d", got, rec.Code)
	}
	if len(lookup.touched) != 1 || lookup.touched[0] != key.KeyID {
		t.Fatalf("last_used not recorded against the key id: %v", lookup.touched)
	}
}

func TestAccessKey_FailuresAreIndistinguishable(t *testing.T) {
	lookup, key := newKeyFixture(t)
	other, _ := GenerateAccessKey()
	revoked := *lookup.keys[key.KeyID]
	revoked.Status = domain.TokenStatusRevoked
	revokedKey, _ := GenerateAccessKey()
	revoked.KeyID, revoked.TokenHash = revokedKey.KeyID, revokedKey.KeyID
	revoked.SecretHash = HashAccessKeySecret(revokedKey.Secret)
	lookup.keys[revokedKey.KeyID] = &revoked

	cases := map[string]string{
		"wrong secret":   key.KeyID + "." + other.Secret,
		"unknown id":     other.Raw,
		"revoked key":    revokedKey.Raw,
		"malformed":      AccessKeyPrefix + "garbage",
		"truncated":      key.Raw[:len(key.Raw)-3],
		"id without key": key.KeyID,
	}
	var want string
	for name, raw := range cases {
		rec := serveWithKey(lookup, nil, raw)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, rec.Code)
		}
		if want == "" {
			want = rec.Body.String()
		}
		if rec.Body.String() != want {
			t.Errorf("%s: body %q differs from %q", name, rec.Body.String(), want)
		}
	}
}

func TestAccessKey_MalformedNeverReachesTheDatabase(t *testing.T) {
	lookup, key := newKeyFixture(t)
	serveWithKey(lookup, nil, key.Raw[:len(key.Raw)-1])
	serveWithKey(lookup, nil, AccessKeyPrefix+"x")
	if lookup.lookups != 0 {
		t.Fatalf("malformed keys cost %d lookups", lookup.lookups)
	}
}

func TestAccessKey_ExpiryNamedOnlyAfterTheSecretVerifies(t *testing.T) {
	lookup, key := newKeyFixture(t)
	past := time.Now().Add(-time.Hour)
	lookup.keys[key.KeyID].ExpiresAt = &past
	if rec := serveWithKey(lookup, nil, key.Raw); !strings.Contains(rec.Body.String(), ErrCodeTokenExpired) {
		t.Fatalf("expired key with the right secret: %q", rec.Body.String())
	}
	other, _ := GenerateAccessKey()
	rec := serveWithKey(lookup, nil, key.KeyID+"."+other.Secret)
	if strings.Contains(rec.Body.String(), ErrCodeTokenExpired) {
		t.Fatal("expiry leaked to a caller that does not hold the secret")
	}
}

func TestAccessKey_DatabaseOutageIsNot401(t *testing.T) {
	lookup, key := newKeyFixture(t)
	lookup.err = storage.ErrPoolBusy
	if rec := serveWithKey(lookup, nil, key.Raw); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("outage answered %d", rec.Code)
	}
}

func TestAccessKey_LookupWithoutKeySupportRefusesKeys(t *testing.T) {
	key, _ := GenerateAccessKey()
	if rec := serveWithKey(&stubLookup{}, nil, key.Raw); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
}

func TestAccessKey_FailureBudgetThrottlesFailuresOnly(t *testing.T) {
	lookup, key := newKeyFixture(t)
	guard := NewKeyFailureGuard(ratelimit.NewMemory(), 3, time.Minute)
	other, _ := GenerateAccessKey()
	for i := 0; i < 3; i++ {
		if rec := serveWithKey(lookup, guard, other.Raw); rec.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d answered %d, want 401", i, rec.Code)
		}
	}
	rec := serveWithKey(lookup, guard, other.Raw)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("over budget answered %d retry-after %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if ok := serveWithKey(lookup, guard, key.Raw); ok.Code != http.StatusOK {
		t.Fatalf("a valid key was throttled by failures: %d", ok.Code)
	}
}

func TestAccessKey_SuccessesSpendNoBudget(t *testing.T) {
	lookup, key := newKeyFixture(t)
	guard := NewKeyFailureGuard(ratelimit.NewMemory(), 1, time.Minute)
	for i := 0; i < 5; i++ {
		if rec := serveWithKey(lookup, guard, key.Raw); rec.Code != http.StatusOK {
			t.Fatalf("success %d answered %d", i, rec.Code)
		}
	}
	other, _ := GenerateAccessKey()
	if rec := serveWithKey(lookup, guard, other.Raw); rec.Code != http.StatusUnauthorized {
		t.Fatalf("first failure answered %d, want 401", rec.Code)
	}
}

type brokenCounter struct{ ratelimit.Counter }

func (c brokenCounter) Peek(ctx context.Context, key string, limit int, window time.Duration) (ratelimit.Result, error) {
	return c.Take(ctx, key, limit, window)
}

func (brokenCounter) Take(context.Context, string, int, time.Duration) (ratelimit.Result, error) {
	return ratelimit.Result{}, errors.New("counter down")
}

func TestAccessKey_GuardThatCannotCountRefusesTheFailure(t *testing.T) {
	lookup, _ := newKeyFixture(t)
	other, _ := GenerateAccessKey()
	guard := NewKeyFailureGuard(brokenCounter{}, 3, time.Minute)
	if rec := serveWithKey(lookup, guard, other.Raw); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("uncountable failure answered %d, want 429", rec.Code)
	}
}

func TestAccessKey_RevokedAfterIssueIsRefusedAtOnce(t *testing.T) {
	lookup, key := newKeyFixture(t)
	if rec := serveWithKey(lookup, nil, key.Raw); rec.Code != http.StatusOK {
		t.Fatalf("active key answered %d", rec.Code)
	}
	lookup.keys[key.KeyID].Status = domain.TokenStatusRevoked
	if rec := serveWithKey(lookup, nil, key.Raw); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked key answered %d", rec.Code)
	}
}

func TestAccessKey_SuspendedOwnerIsRefused(t *testing.T) {
	lookup, key := newKeyFixture(t)
	lookup.user.Active = false
	if rec := serveWithKey(lookup, nil, key.Raw); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a suspended user's key answered %d, want 401", rec.Code)
	}
}

func TestAccessKey_KeepsItsScopesAndProjectBinding(t *testing.T) {
	lookup, key := newKeyFixture(t)
	row := lookup.keys[key.KeyID]
	row.Scopes, row.ProjectID = ScopeRead, "proj-a"
	var got *domain.AccessToken
	probe := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = GetToken(r.Context()) })
	call := func(method string) int {
		got = nil
		req := httptest.NewRequest(method, "/", nil)
		req.Header.Set("Authorization", testTokenBearer+key.Raw)
		rec := httptest.NewRecorder()
		ExtractAuthGuarded(lookup, nil)(RequireAuth(probe)).ServeHTTP(rec, req)
		return rec.Code
	}
	if code := call(http.MethodPost); code != http.StatusForbidden {
		t.Fatalf("a read-only key wrote with %d, want 403", code)
	}
	if code := call(http.MethodGet); code != http.StatusOK || got == nil {
		t.Fatalf("a read-only key could not read: %d", code)
	}
	if TokenBoundToProject(got, "proj-b") || !TokenBoundToProject(got, "proj-a") {
		t.Fatal("the key lost its project binding")
	}
}

package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const failureAddr = "203.0.113.0/24"

type saLookup struct {
	keys    map[string]*domain.ServiceAccountKey
	mu      sync.Mutex
	lookups int
	err     error
}

func (l *saLookup) FindServiceAccountKeyByID(_ context.Context, id string) (*domain.ServiceAccountKey, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lookups++
	if l.err != nil {
		return nil, l.err
	}
	return l.keys[id], nil
}

func newServiceAccountKeyFixture(t *testing.T) (*saLookup, ServiceAccountKey) {
	t.Helper()
	key, err := GenerateServiceAccountKey()
	if err != nil {
		t.Fatal(err)
	}
	return &saLookup{keys: map[string]*domain.ServiceAccountKey{key.KeyID: {
		KeyID: key.KeyID, ServiceAccountID: "sa-1", OrgID: "org-1", SecretHash: HashAccessKeySecret(key.Secret),
		Status: domain.TokenStatusActive, ExpiresAt: time.Now().Add(time.Hour),
	}}}, key
}

func TestServiceAccountKeyShape(t *testing.T) {
	key, err := GenerateServiceAccountKey()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key.KeyID, "EXSK") || !IsServiceAccountKeyShaped(key.Raw) {
		t.Fatalf("key id %q", key.KeyID)
	}
	if id, secret, ok := ParseServiceAccountKey(key.Raw); !ok || id != key.KeyID || secret != key.Secret {
		t.Fatal("a generated key does not parse")
	}
	access, _ := GenerateAccessKey()
	if _, _, ok := ParseServiceAccountKey(access.Raw); ok {
		t.Fatal("an access key parsed as a service account key")
	}
	if _, _, ok := ParseAccessKey(key.Raw); ok {
		t.Fatal("a service account key parsed as an access key")
	}
	if IsAccessKeyShaped(key.Raw) {
		t.Fatal("a service account key claims to be an access key")
	}
	for _, bad := range []string{"", "EXSK", key.Raw[:len(key.Raw)-1], key.KeyID, strings.Replace(key.Raw, "EXSK", "EXSk", 1)} {
		if _, _, ok := ParseServiceAccountKey(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestVerifyServiceAccountKeyAcceptsAGoodKey(t *testing.T) {
	lookup, key := newServiceAccountKeyFixture(t)
	identity, err := VerifyServiceAccountKey(context.Background(), lookup, nil, failureAddr, key.Raw, time.Now())
	if err != nil || identity == nil || *identity != (ServiceAccountIdentity{AccountID: "sa-1", OrgID: "org-1", KeyID: key.KeyID}) {
		t.Fatalf("identity %+v, err %v", identity, err)
	}
}

func TestVerifyServiceAccountKeyRefusesWhateverDoesNotResolve(t *testing.T) {
	cases := map[string]func(*saLookup, *domain.ServiceAccountKey){
		"revoked":           func(_ *saLookup, k *domain.ServiceAccountKey) { k.Status = domain.TokenStatusRevoked },
		"expired":           func(_ *saLookup, k *domain.ServiceAccountKey) { k.ExpiresAt = time.Now().Add(-time.Second) },
		"disabled account":  func(_ *saLookup, k *domain.ServiceAccountKey) { k.AccountDisabled = true },
		"suspended org":     func(_ *saLookup, k *domain.ServiceAccountKey) { k.OrgSuspended = true },
		"suspended maker":   func(_ *saLookup, k *domain.ServiceAccountKey) { k.MakerSuspended = true },
		"no expiry at all":  func(_ *saLookup, k *domain.ServiceAccountKey) { k.ExpiresAt = time.Time{} },
		"unknown key":       func(l *saLookup, k *domain.ServiceAccountKey) { delete(l.keys, k.KeyID) },
		"empty secret hash": func(_ *saLookup, k *domain.ServiceAccountKey) { k.SecretHash = "" },
	}
	for name, spoil := range cases {
		t.Run(name, func(t *testing.T) {
			lookup, key := newServiceAccountKeyFixture(t)
			spoil(lookup, lookup.keys[key.KeyID])
			if identity, err := VerifyServiceAccountKey(context.Background(), lookup, nil, failureAddr, key.Raw, time.Now()); err == nil || identity != nil {
				t.Fatalf("identity %+v, err %v: a key that does not resolve was accepted", identity, err)
			}
		})
	}
}

func TestVerifyServiceAccountKeyNeverReadsTheDatabaseForAMalformedKey(t *testing.T) {
	lookup, key := newServiceAccountKeyFixture(t)
	for _, raw := range []string{key.Raw[:len(key.Raw)-1], "EXSKx", key.KeyID} {
		_, _ = VerifyServiceAccountKey(context.Background(), lookup, nil, failureAddr, raw, time.Now())
	}
	if lookup.lookups != 0 {
		t.Fatalf("%d lookups for malformed keys", lookup.lookups)
	}
}

func TestVerifyServiceAccountKeyOutageIsNotARefusal(t *testing.T) {
	lookup, key := newServiceAccountKeyFixture(t)
	lookup.err = storage.ErrPoolBusy
	guard := NewKeyFailureGuard(ratelimit.NewMemory(), 1, time.Minute)
	for i := 0; i < 3; i++ {
		_, err := VerifyServiceAccountKey(context.Background(), lookup, guard, failureAddr, key.Raw, time.Now())
		if !storage.IsUnavailable(err) || errors.Is(err, ErrServiceAccountKeyRefused) {
			t.Fatalf("outage answered %v", err)
		}
	}
}

// outcome is what a caller of either path learns: whether the failure was spent, and which refusal it got.
type outcome struct {
	spent   bool
	expired bool
	refused bool
}

type countingGuard struct{ spent int }

func (g *countingGuard) Failed(context.Context, string) bool { g.spent++; return true }

func accessKeyOutcome(t *testing.T, spoil func(*domain.AccessToken, *keyLookup), useOther bool) outcome {
	t.Helper()
	lookup, key := newKeyFixture(t)
	spoil(lookup.keys[key.KeyID], lookup)
	raw := key.Raw
	if useOther {
		other, _ := GenerateAccessKey()
		raw = key.KeyID + "." + other.Secret
	}
	guard := &countingGuard{}
	rec := serveWithKey(lookup, guard, raw)
	return outcome{spent: guard.spent == 1, expired: strings.Contains(rec.Body.String(), ErrCodeTokenExpired), refused: rec.Code == http.StatusUnauthorized}
}

func serviceAccountOutcome(t *testing.T, spoil func(*saLookup, *domain.ServiceAccountKey), useOther bool) outcome {
	t.Helper()
	lookup, key := newServiceAccountKeyFixture(t)
	spoil(lookup, lookup.keys[key.KeyID])
	raw := key.Raw
	if useOther {
		other, _ := GenerateServiceAccountKey()
		raw = key.KeyID + "." + other.Secret
	}
	guard := &countingGuard{}
	_, err := VerifyServiceAccountKey(context.Background(), lookup, guard, failureAddr, raw, time.Now())
	return outcome{spent: guard.spent == 1, expired: errors.Is(err, ErrServiceAccountKeyExpired), refused: err != nil}
}

// Each way a key can fail costs the caller the same, and is named the same, as for an access key.
func TestServiceAccountKeyFailuresMatchAccessKeyFailures(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	cases := []struct {
		name     string
		useOther bool
		access   func(*domain.AccessToken, *keyLookup)
		account  func(*saLookup, *domain.ServiceAccountKey)
	}{
		{"wrong secret", true, func(*domain.AccessToken, *keyLookup) {}, func(*saLookup, *domain.ServiceAccountKey) {}},
		{"unknown id", false, func(_ *domain.AccessToken, l *keyLookup) { l.keys = map[string]*domain.AccessToken{} }, func(l *saLookup, k *domain.ServiceAccountKey) { delete(l.keys, k.KeyID) }},
		{"revoked", false, func(k *domain.AccessToken, _ *keyLookup) { k.Status = domain.TokenStatusRevoked }, func(_ *saLookup, k *domain.ServiceAccountKey) { k.Status = domain.TokenStatusRevoked }},
		{"expired", false, func(k *domain.AccessToken, _ *keyLookup) { k.ExpiresAt = &past }, func(_ *saLookup, k *domain.ServiceAccountKey) { k.ExpiresAt = past }},
		{"owner suspended", false, func(_ *domain.AccessToken, l *keyLookup) { l.user.Active = false }, func(_ *saLookup, k *domain.ServiceAccountKey) { k.OrgSuspended = true }},
		{"maker suspended", false, func(_ *domain.AccessToken, l *keyLookup) { l.user.Active = false }, func(_ *saLookup, k *domain.ServiceAccountKey) { k.MakerSuspended = true }},
		{"valid", false, func(*domain.AccessToken, *keyLookup) {}, func(*saLookup, *domain.ServiceAccountKey) {}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := accessKeyOutcome(t, tc.access, tc.useOther)
			got := serviceAccountOutcome(t, tc.account, tc.useOther)
			if got != want {
				t.Fatalf("service account key %+v, access key %+v", got, want)
			}
		})
	}
}

// Unknown ID, wrong secret and revoked key are one answer, and the budget throttles at the same count.
func TestServiceAccountKeyFailuresShareTheBudgetAndOneAnswer(t *testing.T) {
	lookup, key := newServiceAccountKeyFixture(t)
	other, _ := GenerateServiceAccountKey()
	revoked, _ := GenerateServiceAccountKey()
	lookup.keys[revoked.KeyID] = &domain.ServiceAccountKey{KeyID: revoked.KeyID, SecretHash: HashAccessKeySecret(revoked.Secret),
		Status: domain.TokenStatusRevoked, ExpiresAt: time.Now().Add(time.Hour)}
	guard := NewKeyFailureGuard(ratelimit.NewMemory(), 3, time.Minute)
	attempts := []string{other.Raw, key.KeyID + "." + other.Secret, revoked.Raw}
	for i, raw := range attempts {
		if _, err := VerifyServiceAccountKey(context.Background(), lookup, guard, failureAddr, raw, time.Now()); !errors.Is(err, ErrServiceAccountKeyRefused) {
			t.Fatalf("failure %d: %v", i, err)
		}
	}
	if _, err := VerifyServiceAccountKey(context.Background(), lookup, guard, failureAddr, other.Raw, time.Now()); !errors.Is(err, ErrServiceAccountKeyFailures) {
		t.Fatalf("over budget: %v", err)
	}
	if _, err := VerifyServiceAccountKey(context.Background(), lookup, guard, failureAddr, key.Raw, time.Now()); err != nil {
		t.Fatalf("a valid key was throttled by failures: %v", err)
	}
}

// Nothing mounts the verifier yet: a real, stored service account key presented to the request middleware
// is refused exactly as a key nobody issued, and costs the caller no failure.
func TestServiceAccountKeyIsRefusedByTheRequestMiddlewareLikeAnUnknownKey(t *testing.T) {
	accounts, issued := newServiceAccountKeyFixture(t)
	stranger, _ := GenerateServiceAccountKey()
	lookup := &serviceAwareLookup{keyLookup: &keyLookup{}, accounts: accounts}
	guard := &countingGuard{}

	known := serveWithKey(lookup, guard, issued.Raw)
	unknown := serveWithKey(lookup, guard, stranger.Raw)
	if known.Code != http.StatusUnauthorized || known.Code != unknown.Code || known.Body.String() != unknown.Body.String() {
		t.Fatalf("issued key: %d %q; unknown key: %d %q", known.Code, known.Body.String(), unknown.Code, unknown.Body.String())
	}
	if accounts.lookups != 0 {
		t.Fatalf("the middleware read the service account table %d times", accounts.lookups)
	}
	if guard.spent != 0 {
		t.Fatalf("the middleware spent %d failures on a key it does not know", guard.spent)
	}
}

type serviceAwareLookup struct {
	*keyLookup
	accounts *saLookup
}

func (l *serviceAwareLookup) FindServiceAccountKeyByID(ctx context.Context, id string) (*domain.ServiceAccountKey, error) {
	return l.accounts.FindServiceAccountKeyByID(ctx, id)
}

package handler

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/excalibase/provisioning-poc/pkg/vault"
)

type ringKeyPair struct {
	priv *ecdsa.PrivateKey
	kid  string
	pem  string
}

func newRingKeyPair(t *testing.T) ringKeyPair {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	publicPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	kid, err := vault.KIDFromPublicPEM(publicPEM)
	if err != nil {
		t.Fatal(err)
	}
	return ringKeyPair{priv: priv, kid: kid, pem: publicPEM}
}

func putRing(t *testing.T, v *fakeVault, current ringKeyPair, others ...ringKeyPair) {
	t.Helper()
	ring := vault.SigningRing{Current: vault.RingKey{KID: current.kid, PublicPEM: current.pem}}
	if len(others) > 0 {
		ring.Previous = &vault.RingKey{KID: others[0].kid, PublicPEM: others[0].pem}
	}
	encoded, err := json.Marshal(ring)
	if err != nil {
		t.Fatal(err)
	}
	v.data["pki/signing/ring"] = map[string]string{"ring": string(encoded)}
}

type cacheClock struct{ now time.Time }

func (c *cacheClock) Now() time.Time { return c.now }

func newTestKeyCache(v *fakeVault, clock *cacheClock) *verifierKeys {
	return newVerifierKeys(v, 30*time.Second, 10*time.Second, clock.Now)
}

func signedWith(t *testing.T, pair ringKeyPair, kid string) *jwt.Token {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"projectId": "p"})
	if kid != "" {
		token.Header["kid"] = kid
	}
	signed, err := token.SignedString(pair.priv)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _, err := jwt.NewParser().ParseUnverified(signed, jwt.MapClaims{})
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestVerifierKeysPickTheKeyByKidAndTryAllForAKidlessToken(t *testing.T) {
	current, previous := newRingKeyPair(t), newRingKeyPair(t)
	v := newFakeVault()
	putRing(t, v, current, previous)
	cache := newTestKeyCache(v, &cacheClock{now: time.Unix(1000, 0)})
	got, err := cache.keyfunc(signedWith(t, previous, previous.kid))
	if err != nil {
		t.Fatal(err)
	}
	if key, ok := got.(*ecdsa.PublicKey); !ok || !key.Equal(&previous.priv.PublicKey) {
		t.Fatalf("got %T", got)
	}
	got, err = cache.keyfunc(signedWith(t, previous, ""))
	if err != nil {
		t.Fatal(err)
	}
	if set, ok := got.(jwt.VerificationKeySet); !ok || len(set.Keys) != 2 {
		t.Fatalf("a token without a kid must be tried against every key: %T %v", got, got)
	}
}

func TestVerifierKeysRefuseAKidNoKeyHas(t *testing.T) {
	current, stranger := newRingKeyPair(t), newRingKeyPair(t)
	v := newFakeVault()
	putRing(t, v, current)
	cache := newTestKeyCache(v, &cacheClock{now: time.Unix(1000, 0)})
	if _, err := cache.keyfunc(signedWith(t, stranger, stranger.kid)); err == nil {
		t.Fatal("an unknown kid must be refused")
	}
}

func TestVerifierKeysPickUpAPromotedKeyOnTheFirstTokenThatNamesIt(t *testing.T) {
	old, next := newRingKeyPair(t), newRingKeyPair(t)
	v := newFakeVault()
	putRing(t, v, old)
	clock := &cacheClock{now: time.Unix(1000, 0)}
	cache := newTestKeyCache(v, clock)
	if _, err := cache.keyfunc(signedWith(t, old, old.kid)); err != nil {
		t.Fatal(err)
	}
	putRing(t, v, next, old)
	clock.now = clock.now.Add(11 * time.Second)
	if _, err := cache.keyfunc(signedWith(t, next, next.kid)); err != nil {
		t.Fatalf("the new kid must trigger a refetch: %v", err)
	}
}

func TestVerifierKeysRefetchUnknownKidsNoMoreOftenThanTheRetryGap(t *testing.T) {
	current, stranger := newRingKeyPair(t), newRingKeyPair(t)
	v := newFakeVault()
	putRing(t, v, current)
	clock := &cacheClock{now: time.Unix(1000, 0)}
	cache := newTestKeyCache(v, clock)
	_, _ = cache.keyfunc(signedWith(t, current, current.kid))
	putRing(t, v, stranger, current)
	if _, err := cache.keyfunc(signedWith(t, stranger, stranger.kid)); err == nil {
		t.Fatal("inside the retry gap the vault must not be asked again")
	}
}

func TestVerifierKeysRefuseARetiredKeyOnceTheCacheExpires(t *testing.T) {
	old, next := newRingKeyPair(t), newRingKeyPair(t)
	v := newFakeVault()
	putRing(t, v, next, old)
	clock := &cacheClock{now: time.Unix(1000, 0)}
	cache := newTestKeyCache(v, clock)
	if _, err := cache.keyfunc(signedWith(t, old, old.kid)); err != nil {
		t.Fatal(err)
	}
	putRing(t, v, next)
	clock.now = clock.now.Add(31 * time.Second)
	if _, err := cache.keyfunc(signedWith(t, old, old.kid)); err == nil {
		t.Fatal("a retired key must be refused within the cache TTL")
	}
}

func TestVerifierKeysKeepTheHeldKeysWhenARefreshFails(t *testing.T) {
	current := newRingKeyPair(t)
	v := newFakeVault()
	putRing(t, v, current)
	clock := &cacheClock{now: time.Unix(1000, 0)}
	cache := newTestKeyCache(v, clock)
	_, _ = cache.keyfunc(signedWith(t, current, current.kid))
	delete(v.data, "pki/signing/ring")
	delete(v.data, "pki/signing/public")
	clock.now = clock.now.Add(time.Minute)
	if _, err := cache.keyfunc(signedWith(t, current, current.kid)); err != nil {
		t.Fatalf("a vault blip must not take verification down: %v", err)
	}
}

func TestVerifierKeysFailClosedWithNothingLoaded(t *testing.T) {
	cache := newTestKeyCache(newFakeVault(), &cacheClock{now: time.Unix(1000, 0)})
	current := newRingKeyPair(t)
	if _, err := cache.keyfunc(signedWith(t, current, current.kid)); err == nil {
		t.Fatal("no keys must fail closed")
	}
}

type countingReader struct {
	inner keyReader
	reads int
	down  bool
}

func (c *countingReader) Get(path string) (map[string]string, error) {
	c.reads++
	if c.down {
		return nil, errors.New("vault down")
	}
	return c.inner.Get(path)
}

// A vault that is down must not be hit by every request once the cache is old: one try per retry gap.
func TestVerifierKeysBackOffWhileTheVaultIsDown(t *testing.T) {
	v := newFakeVault()
	pair := newRingKeyPair(t)
	putRing(t, v, pair)
	reader := &countingReader{inner: v}
	clock := &cacheClock{now: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)}
	cache := newVerifierKeys(reader, 30*time.Second, 10*time.Second, clock.Now)
	if _, err := cache.keysFor(pair.kid); err != nil {
		t.Fatal(err)
	}
	reader.down = true
	clock.now = clock.now.Add(40 * time.Second)
	reader.reads = 0
	for range 50 {
		_, _ = cache.keysFor(pair.kid)
	}
	if reader.reads != 1 {
		t.Fatalf("vault read %d times in one retry gap, want 1", reader.reads)
	}
	clock.now = clock.now.Add(11 * time.Second)
	_, _ = cache.keysFor(pair.kid)
	if reader.reads != 2 {
		t.Fatalf("reads = %d after the gap, want 2", reader.reads)
	}
}

// Keys that cannot be refreshed past the bound are not trusted: after an emergency a retired key must not
// stay valid forever behind a vault outage.
func TestVerifierKeysFailClosedOnceStalerThanTheBound(t *testing.T) {
	v := newFakeVault()
	pair := newRingKeyPair(t)
	putRing(t, v, pair)
	reader := &countingReader{inner: v}
	clock := &cacheClock{now: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)}
	cache := newVerifierKeys(reader, 30*time.Second, 10*time.Second, clock.Now)
	if _, err := cache.keysFor(pair.kid); err != nil {
		t.Fatal(err)
	}
	reader.down = true
	clock.now = clock.now.Add(verifierKeysMaxStale - time.Second)
	if _, err := cache.keysFor(pair.kid); err != nil {
		t.Fatalf("inside the bound the held keys still verify: %v", err)
	}
	clock.now = clock.now.Add(2 * time.Second)
	if _, err := cache.keysFor(pair.kid); err == nil {
		t.Fatal("keys older than the bound must not verify")
	}
	reader.down = false
	clock.now = clock.now.Add(verifierKeysRetryGap)
	if _, err := cache.keysFor(pair.kid); err != nil {
		t.Fatalf("a recovered vault must restore verification: %v", err)
	}
}

// Before the first successful load the vault must still be asked once per retry gap, not once per request.
func TestVerifierKeysBackOffBeforeTheFirstSuccessfulLoad(t *testing.T) {
	reader := &countingReader{inner: newFakeVault(), down: true}
	clock := &cacheClock{now: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)}
	cache := newVerifierKeys(reader, 30*time.Second, 10*time.Second, clock.Now)
	for range 100 {
		if _, err := cache.keysFor("k"); err == nil {
			t.Fatal("no keys are loaded: must fail")
		}
	}
	if reader.reads != 1 {
		t.Fatalf("vault read %d times inside one retry gap, want 1", reader.reads)
	}
	clock.now = clock.now.Add(11 * time.Second)
	_, _ = cache.keysFor("k")
	if reader.reads != 2 {
		t.Fatalf("reads = %d after the gap, want 2", reader.reads)
	}
}

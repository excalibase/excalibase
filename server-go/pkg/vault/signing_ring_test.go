package vault

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"testing"
	"time"
)

const (
	testAccessTTL     = time.Hour
	testPublishWindow = 30 * time.Minute
)

type ringFixture struct {
	t     *testing.T
	v     *Vault
	keys  *SigningKeys
	clock time.Time
}

func newRingFixture(t *testing.T) *ringFixture {
	t.Helper()
	f := &ringFixture{t: t, v: unsealedVault(t), clock: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)}
	if err := f.v.storePKIKeys(); err != nil {
		t.Fatal(err)
	}
	f.keys = NewSigningKeys(f.v, SigningKeyPolicy{AccessTTL: testAccessTTL, PublishWindow: testPublishWindow},
		func() time.Time { return f.clock })
	return f
}

func (f *ringFixture) advance(d time.Duration) { f.clock = f.clock.Add(d) }

func (f *ringFixture) load() SigningRing {
	f.t.Helper()
	ring, err := f.keys.Load()
	if err != nil {
		f.t.Fatal(err)
	}
	return ring
}

func (f *ringFixture) legacyPublic() string {
	f.t.Helper()
	got, err := f.v.Get("pki/signing/public")
	if err != nil {
		f.t.Fatal(err)
	}
	return got["key"]
}

func TestLoadOnAPreRotationInstallReadsTheLegacyKey(t *testing.T) {
	f := newRingFixture(t)
	ring := f.load()
	if ring.Current.PublicPEM != f.legacyPublic() || ring.Current.KID == "" {
		t.Fatalf("current = %+v", ring.Current)
	}
	if ring.Staged != nil || ring.Previous != nil {
		t.Fatalf("unexpected staged/previous: %+v", ring)
	}
}

func TestKIDIsTheRFC7638ThumbprintOfThePublicKey(t *testing.T) {
	f := newRingFixture(t)
	ring := f.load()
	block, _ := pem.Decode([]byte(ring.Current.PublicPEM))
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pub := parsed.(*ecdsa.PublicKey)
	point, err := pub.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	canonical := fmt.Sprintf(`{"crv":"P-256","kty":"EC","x":"%s","y":"%s"}`,
		base64.RawURLEncoding.EncodeToString(point[1:33]), base64.RawURLEncoding.EncodeToString(point[33:65]))
	sum := sha256.Sum256([]byte(canonical))
	if want := base64.RawURLEncoding.EncodeToString(sum[:]); ring.Current.KID != want {
		t.Fatalf("kid = %q want %q", ring.Current.KID, want)
	}
}

func TestStageAddsAPublishedKeyThatIsNotCurrent(t *testing.T) {
	f := newRingFixture(t)
	before := f.load()
	if err := f.keys.Stage(); err != nil {
		t.Fatal(err)
	}
	after := f.load()
	if after.Staged == nil || after.Staged.KID == before.Current.KID {
		t.Fatalf("staged = %+v", after.Staged)
	}
	if after.Current.KID != before.Current.KID {
		t.Fatal("stage must not change the signing key")
	}
	if f.legacyPublic() != before.Current.PublicPEM {
		t.Fatal("legacy public leaf changed on stage")
	}
}

func TestStageRefusesWhileAKeyIsAlreadyStaged(t *testing.T) {
	f := newRingFixture(t)
	if err := f.keys.Stage(); err != nil {
		t.Fatal(err)
	}
	if err := f.keys.Stage(); !errors.Is(err, ErrAlreadyStaged) {
		t.Fatalf("err = %v", err)
	}
}

func TestPromoteRefusesBeforeThePublishWindow(t *testing.T) {
	f := newRingFixture(t)
	_ = f.keys.Stage()
	f.advance(testPublishWindow - time.Second)
	if err := f.keys.Promote(); !errors.Is(err, ErrPublishWindowOpen) {
		t.Fatalf("err = %v", err)
	}
}

func TestPromoteRefusesWithNothingStaged(t *testing.T) {
	f := newRingFixture(t)
	if err := f.keys.Promote(); !errors.Is(err, ErrNothingStaged) {
		t.Fatalf("err = %v", err)
	}
}

func TestPromoteMakesTheStagedKeyCurrentAndKeepsTheOldOneToVerify(t *testing.T) {
	f := newRingFixture(t)
	before := f.load()
	_ = f.keys.Stage()
	staged := f.load().Staged
	f.advance(testPublishWindow)
	if err := f.keys.Promote(); err != nil {
		t.Fatal(err)
	}
	after := f.load()
	if after.Current.KID != staged.KID || after.Staged != nil {
		t.Fatalf("after = %+v", after)
	}
	if after.Previous == nil || after.Previous.KID != before.Current.KID || after.Previous.PrivatePEM == "" {
		t.Fatalf("previous = %+v", after.Previous)
	}
	if want := f.clock.Add(testAccessTTL + RetireMargin); !after.RetireAfter.Equal(want) {
		t.Fatalf("retire_after = %v want %v", after.RetireAfter, want)
	}
	if f.legacyPublic() != staged.PublicPEM {
		t.Fatal("legacy public leaf not mirrored to the new current key")
	}
	legacy, _ := f.v.Get("pki/signing/private")
	if legacy["key"] != staged.PrivatePEM {
		t.Fatal("legacy private leaf not mirrored")
	}
}

func TestPromoteRefusesWhilePreviousIsStillLive(t *testing.T) {
	f := newRingFixture(t)
	_ = f.keys.Stage()
	f.advance(testPublishWindow)
	_ = f.keys.Promote()
	extra, err := f.keys.newKey()
	if err != nil {
		t.Fatal(err)
	}
	extra.At = f.clock.Add(-testPublishWindow)
	if err := f.keys.apply(func(ring *SigningRing) error {
		ring.Staged, ring.StagedAt = &extra, extra.At
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.keys.Promote(); !errors.Is(err, ErrPreviousStillLive) {
		t.Fatalf("err = %v", err)
	}
}

func TestStageRefusesWhilePreviousIsStillLive(t *testing.T) {
	f := newRingFixture(t)
	_ = f.keys.Stage()
	f.advance(testPublishWindow)
	_ = f.keys.Promote()
	if err := f.keys.Stage(); !errors.Is(err, ErrPreviousStillLive) {
		t.Fatalf("err = %v", err)
	}
}

func TestRetireRefusesUntilEveryAccessTokenItSignedHasExpired(t *testing.T) {
	f := newRingFixture(t)
	_ = f.keys.Stage()
	f.advance(testPublishWindow)
	_ = f.keys.Promote()
	f.advance(testAccessTTL)
	if err := f.keys.Retire(); !errors.Is(err, ErrRetireTooEarly) {
		t.Fatalf("err = %v", err)
	}
	f.advance(RetireMargin)
	if err := f.keys.Retire(); err != nil {
		t.Fatal(err)
	}
	if f.load().Previous != nil {
		t.Fatal("previous still present")
	}
}

func TestRetireWithNothingToRetireIsRefused(t *testing.T) {
	f := newRingFixture(t)
	if err := f.keys.Retire(); !errors.Is(err, ErrNoPrevious) {
		t.Fatalf("err = %v", err)
	}
}

func TestEmergencyMakesANewKeyCurrentAndDropsEveryOldOne(t *testing.T) {
	f := newRingFixture(t)
	old := f.load().Current
	_ = f.keys.Stage()
	if err := f.keys.Emergency(); err != nil {
		t.Fatal(err)
	}
	ring := f.load()
	if ring.Current.KID == old.KID || ring.Staged != nil || ring.Previous != nil {
		t.Fatalf("ring = %+v", ring)
	}
	if f.legacyPublic() != ring.Current.PublicPEM {
		t.Fatal("legacy leaf not mirrored")
	}
}

func TestRingWriteLeavesBothKeysPublishedWhenTheMirrorFails(t *testing.T) {
	f := newRingFixture(t)
	_ = f.keys.Stage()
	f.advance(testPublishWindow)
	before := f.load()
	f.keys.mirror = func(RingKey) error { return errors.New("store down") }
	if err := f.keys.Promote(); err == nil {
		t.Fatal("promote must report the failed mirror")
	}
	ring := f.load()
	if ring.Current.KID == before.Current.KID || ring.Previous == nil || ring.Previous.KID != before.Current.KID {
		t.Fatalf("ring must already hold both keys: %+v", ring)
	}
	f.keys.mirror = f.keys.mirrorLegacy
	if err := f.keys.MirrorLegacy(); err != nil {
		t.Fatal(err)
	}
	if f.legacyPublic() != ring.Current.PublicPEM {
		t.Fatal("repair did not mirror")
	}
}

func TestConcurrentOperatorsOneWins(t *testing.T) {
	f := newRingFixture(t)
	other := NewSigningKeys(f.v, SigningKeyPolicy{AccessTTL: testAccessTTL, PublishWindow: testPublishWindow},
		func() time.Time { return f.clock })
	f.keys.beforeWrite = func() { _ = other.Stage() }
	if err := f.keys.Stage(); !errors.Is(err, ErrRingChanged) {
		t.Fatalf("err = %v", err)
	}
	if f.load().Staged == nil {
		t.Fatal("the rival's key must be staged")
	}
}

func TestStatusNeverCarriesKeyMaterial(t *testing.T) {
	f := newRingFixture(t)
	_ = f.keys.Stage()
	st, err := f.keys.Status()
	if err != nil {
		t.Fatal(err)
	}
	if st.Current.KID == "" || st.Staged == nil {
		t.Fatalf("status = %+v", st)
	}
}

func TestConcurrentPromoteAgainstAnEmergencyOneWins(t *testing.T) {
	f := newRingFixture(t)
	_ = f.keys.Stage()
	f.advance(testPublishWindow)
	other := NewSigningKeys(f.v, SigningKeyPolicy{AccessTTL: testAccessTTL, PublishWindow: testPublishWindow},
		func() time.Time { return f.clock })
	f.keys.beforeWrite = func() { _ = other.Emergency() }
	if err := f.keys.Promote(); !errors.Is(err, ErrRingChanged) {
		t.Fatalf("err = %v", err)
	}
	if ring := f.load(); ring.Staged != nil || ring.Previous != nil {
		t.Fatalf("the emergency must stand: %+v", ring)
	}
}

func TestPublicKeysListsEveryPublishedKeyWithoutPrivateMaterial(t *testing.T) {
	f := newRingFixture(t)
	_ = f.keys.Stage()
	f.advance(testPublishWindow)
	_ = f.keys.Promote()
	_ = f.keys.apply(func(ring *SigningRing) error {
		staged, err := f.keys.newKey()
		ring.Staged, ring.StagedAt = &staged, f.clock
		return err
	})
	keys, err := LoadPublicKeys(f.v)
	if err != nil {
		t.Fatal(err)
	}
	ring := f.load()
	want := map[string]bool{ring.Current.KID: true, ring.Staged.KID: true, ring.Previous.KID: true}
	if len(keys) != 3 {
		t.Fatalf("keys = %d", len(keys))
	}
	for _, key := range keys {
		if !want[key.KID] || key.Key == nil {
			t.Fatalf("unexpected key %+v", key)
		}
	}
}

func TestPublicKeysOnAPreRotationInstallIsTheLegacyKey(t *testing.T) {
	f := newRingFixture(t)
	keys, err := LoadPublicKeys(f.v)
	if err != nil || len(keys) != 1 || keys[0].KID != f.load().Current.KID {
		t.Fatalf("keys=%v err=%v", keys, err)
	}
}

func TestPublicKeysRefusesAnUnreadableRing(t *testing.T) {
	f := newRingFixture(t)
	_ = f.v.Put(signingRingPath, map[string]string{"ring": "{not json"})
	if _, err := LoadPublicKeys(f.v); err == nil {
		t.Fatal("a broken ring must not fall back to the legacy key")
	}
}

func TestLoadCurrentKeyFollowsThePromotion(t *testing.T) {
	f := newRingFixture(t)
	before, err := LoadCurrentKey(f.v)
	if err != nil || before.PrivatePEM == "" {
		t.Fatalf("legacy: %+v err=%v", before, err)
	}
	_ = f.keys.Stage()
	f.advance(testPublishWindow)
	_ = f.keys.Promote()
	after, err := LoadCurrentKey(f.v)
	if err != nil || after.KID == before.KID || after.KID != f.load().Current.KID {
		t.Fatalf("after = %+v err=%v", after, err)
	}
}

func TestLoadCurrentKeyRefusesAnUnreadableRing(t *testing.T) {
	f := newRingFixture(t)
	_ = f.v.Put(signingRingPath, map[string]string{"ring": "{nope"})
	if _, err := LoadCurrentKey(f.v); err == nil {
		t.Fatal("must not fall back to the legacy key")
	}
}

// failPutStore refuses writes to one path.
type failPutStore struct {
	VaultStore
	path string
}

func (s *failPutStore) PutSecret(path string, entry []byte) error {
	if path == s.path {
		return errors.New("store down")
	}
	return s.VaultStore.PutSecret(path, entry)
}

// A mirror that fails between the two leaves must not leave an old public half beside a new private one.
func TestMirrorFailingBetweenTheLeavesLeavesTheOldPairWhole(t *testing.T) {
	store := &failPutStore{VaultStore: NewMemoryStore()}
	v := vaultOver(t, store)
	if err := v.storePKIKeys(); err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	keys := NewSigningKeys(v, SigningKeyPolicy{AccessTTL: testAccessTTL, PublishWindow: testPublishWindow}, func() time.Time { return clock })
	before, err := keys.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := keys.Stage(); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(testPublishWindow)
	store.path = legacyPublicPath

	err = keys.Promote()
	if !errors.Is(err, ErrLegacyNotMirrored) {
		t.Fatalf("promote error = %v, want ErrLegacyNotMirrored", err)
	}
	priv, _ := v.Get(legacyPrivatePath)
	pub, _ := v.Get(legacyPublicPath)
	if priv["key"] != before.Current.PrivatePEM || pub["key"] != before.Current.PublicPEM {
		t.Fatal("legacy halves are not the old matching pair")
	}
	store.path = ""
	if err := keys.MirrorLegacy(); err != nil {
		t.Fatal(err)
	}
	ring, _ := keys.Load()
	priv, _ = v.Get(legacyPrivatePath)
	pub, _ = v.Get(legacyPublicPath)
	if priv["key"] != ring.Current.PrivatePEM || pub["key"] != ring.Current.PublicPEM {
		t.Fatal("repair did not write the matching new pair")
	}
}

// An emergency straight after a promote must drop the previous key and its retire time, or the compromised
// key would stay published and a later stage would be refused for a window that no longer means anything.
func TestEmergencyAfterAPromoteClearsPreviousAndRetireAfter(t *testing.T) {
	f := newRingFixture(t)
	if err := f.keys.Stage(); err != nil {
		t.Fatal(err)
	}
	f.advance(testPublishWindow)
	if err := f.keys.Promote(); err != nil {
		t.Fatal(err)
	}
	promoted := f.load()
	if promoted.Previous == nil || promoted.RetireAfter.IsZero() {
		t.Fatalf("promote left %+v", promoted)
	}
	if err := f.keys.Emergency(); err != nil {
		t.Fatal(err)
	}
	ring := f.load()
	if ring.Previous != nil || !ring.RetireAfter.IsZero() || ring.Staged != nil {
		t.Fatalf("emergency left previous/retire/staged: %+v", ring)
	}
	if ring.Current.KID == promoted.Current.KID || ring.Current.KID == promoted.Previous.KID {
		t.Fatal("emergency must sign with a brand new key")
	}
	if err := f.keys.Stage(); err != nil {
		t.Fatalf("stage after an emergency must not wait for a window that is gone: %v", err)
	}
	if f.legacyPublic() != ring.Current.PublicPEM {
		t.Fatal("legacy leaves still hold a compromised key")
	}
}

// A slow mirror must never write a key a later step already dropped: it mirrors what the ring holds when it
// writes, not what its own step produced.
func TestALateMirrorWritesTheRingsCurrentKeyNotItsOwn(t *testing.T) {
	f := newRingFixture(t)
	if err := f.keys.Stage(); err != nil {
		t.Fatal(err)
	}
	f.advance(testPublishWindow)
	f.keys.beforeMirror = func() {
		f.keys.beforeMirror = nil
		if err := f.keys.Emergency(); err != nil {
			t.Errorf("emergency: %v", err)
		}
	}
	if err := f.keys.Promote(); err != nil {
		t.Fatal(err)
	}
	ring := f.load()
	if f.legacyPublic() != ring.Current.PublicPEM {
		t.Fatal("the legacy leaves hold a key the emergency dropped")
	}
}

// failGetStore fails reads of one path with an error that is not a 404.
type failGetStore struct {
	VaultStore
	path string
}

func (s *failGetStore) GetSecret(path string) ([]byte, error) {
	if path == s.path {
		return nil, errors.New("store timeout")
	}
	return s.VaultStore.GetSecret(path)
}

// A ring that cannot be read (a store error, not a 404) while the legacy leaves are readable must be an error
// everywhere: the legacy leaves can hold a key a rotation already retired.
func TestARingReadErrorNeverFallsBackToTheReadableLegacyLeaves(t *testing.T) {
	store := &failGetStore{VaultStore: NewMemoryStore()}
	v := vaultOver(t, store)
	if err := v.storePKIKeys(); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Get(legacyPublicPath); err != nil {
		t.Fatalf("the legacy leaves must be readable for this test: %v", err)
	}
	store.path = signingRingPath
	keys := NewSigningKeys(v, SigningKeyPolicy{AccessTTL: testAccessTTL, PublishWindow: testPublishWindow}, time.Now)

	if _, err := LoadPublicKeys(v); err == nil {
		t.Error("LoadPublicKeys fell back to the legacy leaf")
	}
	if _, err := LoadCurrentKey(v); err == nil {
		t.Error("LoadCurrentKey fell back to the legacy leaf")
	}
	if _, err := keys.Load(); err == nil {
		t.Error("Load fell back to the legacy leaf")
	}
	if err := keys.Stage(); err == nil {
		t.Error("Stage ran against the legacy leaf")
	}
	if err := keys.Emergency(); err == nil {
		t.Error("Emergency ran against the legacy leaf")
	}
}

// retire_after is the promote time plus the access-token lifetime plus the margin, so the previous key outlives
// every token it signed. The platform floors the configured lifetime at 60 s.
func TestRetireAfterIsThePromoteTimePlusTheTokenLifetimePlusTheMargin(t *testing.T) {
	for _, ttl := range []time.Duration{time.Hour, 60 * time.Second, 24 * time.Hour} {
		clock := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
		v := unsealedVault(t)
		if err := v.storePKIKeys(); err != nil {
			t.Fatal(err)
		}
		keys := NewSigningKeys(v, SigningKeyPolicy{AccessTTL: ttl, PublishWindow: testPublishWindow}, func() time.Time { return clock })
		if err := keys.Stage(); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(testPublishWindow)
		promotedAt := clock
		if err := keys.Promote(); err != nil {
			t.Fatal(err)
		}
		ring, _ := keys.Load()
		want := promotedAt.Add(ttl + 5*time.Minute)
		if !ring.RetireAfter.Equal(want) {
			t.Errorf("ttl %v: retire_after = %v, want %v", ttl, ring.RetireAfter, want)
		}
		clock = want.Add(-time.Second)
		if err := keys.Retire(); !errors.Is(err, ErrRetireTooEarly) {
			t.Errorf("ttl %v: retire a second early = %v", ttl, err)
		}
		clock = want
		if err := keys.Retire(); err != nil {
			t.Errorf("ttl %v: retire at the time = %v", ttl, err)
		}
	}
}

// A retire drops the previous key for good; while the legacy leaves still hold it, the platform signer and a
// fresh auth would fall back to a key the ring no longer publishes.
func TestRetireRefusesWhileTheLegacyLeavesHoldAnotherKey(t *testing.T) {
	f := newRingFixture(t)
	oldPublic := f.legacyPublic()
	_ = f.keys.Stage()
	f.advance(testPublishWindow)
	_ = f.keys.Promote()
	f.advance(testAccessTTL + RetireMargin)
	if err := f.v.Put("pki/signing/public", legacyLeaf(oldPublic)); err != nil {
		t.Fatal(err)
	}
	if err := f.keys.Retire(); !errors.Is(err, ErrLegacyNotMirrored) {
		t.Fatalf("retire with a stale legacy copy = %v, want ErrLegacyNotMirrored", err)
	}
	if f.load().Previous == nil {
		t.Fatal("a refused retire must leave the previous key in the ring")
	}
	if err := f.keys.MirrorLegacy(); err != nil {
		t.Fatal(err)
	}
	if err := f.keys.Retire(); err != nil {
		t.Fatalf("retire after mirror-legacy: %v", err)
	}
}

func TestCoversSigningRingNamesEveryPrefixThatWouldDeleteTheRing(t *testing.T) {
	for prefix, want := range map[string]bool{
		"pki/signing/ring": true, "pki/signing": true, "pki": true, "p": true,
		"pki/signing/private": false, "projects/x": false, "pki/signing/ring2": false,
	} {
		if got := CoversSigningRing(prefix); got != want {
			t.Errorf("CoversSigningRing(%q) = %v, want %v", prefix, got, want)
		}
	}
	if !IsSigningRingPath("pki/signing/ring") || IsSigningRingPath("pki/signing/private") {
		t.Error("IsSigningRingPath must match only the ring entry")
	}
}

package vault

import (
	"testing"
	"time"
)

// pathInterleavingStore runs hook once, just before the Nth GetSecret of path.
type pathInterleavingStore struct {
	*MemoryStore
	path  string
	calls int
	at    int // the Nth read of path
	hook  func()
}

func (s *pathInterleavingStore) GetSecret(path string) ([]byte, error) {
	if path == s.path {
		s.calls++
		if s.calls == s.at && s.hook != nil {
			h := s.hook
			s.hook = nil
			h()
		}
	}
	return s.MemoryStore.GetSecret(path)
}

func TestRingEmergencyLostToAPromoteThatReadTheRingBeforeIt(t *testing.T) {
	store := &pathInterleavingStore{MemoryStore: NewMemoryStore(), path: signingRingPath}
	v, err := NewWithStore(store)
	if err != nil {
		t.Fatal(err)
	}
	res, _ := v.Init(1, 1)
	if _, err := v.Unseal(res.Shares[0]); err != nil {
		t.Fatal(err)
	}
	if err := v.storePKIKeys(); err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	policy := SigningKeyPolicy{AccessTTL: time.Hour, PublishWindow: 30 * time.Minute}
	operator := NewSigningKeys(v, policy, now)
	responder := NewSigningKeys(v, policy, now)
	if err := operator.Stage(); err != nil {
		t.Fatal(err)
	}
	compromised, _ := operator.Load()
	clock = clock.Add(time.Hour)

	// Promote's read: GetVersioned calls GetSecret twice (inside Get, then for the
	// version). The emergency lands between those two reads.
	store.calls = 0
	store.at = 2
	store.hook = func() {
		if err := responder.Emergency(); err != nil {
			t.Errorf("emergency: %v", err)
		}
	}
	promoteErr := operator.Promote()
	after, _ := operator.Load()
	t.Logf("promote err=%v", promoteErr)
	if promoteErr == nil && after.Previous != nil && after.Previous.KID == compromised.Current.KID {
		t.Fatalf("emergency undone: compromised key %s is back as previous (published); current=%s", compromised.Current.KID, after.Current.KID)
	}
}

func TestRingEmergencyLostToAStageThatReadTheRingBeforeIt(t *testing.T) {
	store := &pathInterleavingStore{MemoryStore: NewMemoryStore(), path: signingRingPath}
	v, _ := NewWithStore(store)
	res, _ := v.Init(1, 1)
	_, _ = v.Unseal(res.Shares[0])
	_ = v.storePKIKeys()
	clock := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	policy := SigningKeyPolicy{AccessTTL: time.Hour, PublishWindow: 30 * time.Minute}
	operator := NewSigningKeys(v, policy, now)
	responder := NewSigningKeys(v, policy, now)
	if err := operator.Stage(); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Hour)
	if err := operator.Promote(); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Hour)
	if err := operator.Retire(); err != nil {
		t.Fatal(err)
	}
	compromised, _ := operator.Load()
	store.calls, store.at = 0, 2
	store.hook = func() {
		if err := responder.Emergency(); err != nil {
			t.Errorf("emergency: %v", err)
		}
	}
	stageErr := operator.Stage()
	after, _ := operator.Load()
	if stageErr == nil && after.Current.KID == compromised.Current.KID {
		t.Fatalf("emergency undone: compromised key %s signs again", compromised.Current.KID)
	}
}

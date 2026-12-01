package vault

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// rendezvousStore holds the first `parties` GetBarrier calls until all of them
// have arrived, so two replicas both see "not initialized" before either
// writes: the race two provisioning pods have on a fresh database.
type rendezvousStore struct {
	VaultStore
	mu      sync.Mutex
	parties int
	arrived int
	armed   bool
	release chan struct{}
}

func newRendezvousStore(inner VaultStore, parties int) *rendezvousStore {
	return &rendezvousStore{VaultStore: inner, parties: parties, release: make(chan struct{})}
}

// arm starts the rendezvous; reads before it pass straight through.
func (s *rendezvousStore) arm() { s.mu.Lock(); s.armed = true; s.mu.Unlock() }

func (s *rendezvousStore) GetBarrier() ([]byte, []byte, error) {
	enc, meta, err := s.VaultStore.GetBarrier()
	s.mu.Lock()
	if !s.armed {
		s.mu.Unlock()
		return enc, meta, err
	}
	s.arrived++
	if s.arrived == s.parties {
		close(s.release)
	}
	waiting := s.arrived <= s.parties
	s.mu.Unlock()
	if waiting {
		select {
		case <-s.release:
		case <-time.After(5 * time.Second):
		}
	}
	return enc, meta, err
}

func TestInitLetsExactlyOneOfTwoReplicasWin(t *testing.T) {
	shared := NewMemoryStore()
	gated := newRendezvousStore(shared, 2)
	a, _ := NewWithStore(gated)
	b, _ := NewWithStore(gated)
	gated.arm()

	results := make(chan error, 2)
	for _, v := range []*Vault{a, b} {
		go func() { _, err := v.Init(1, 1); results <- err }()
	}
	var wins, losses int
	for range 2 {
		switch err := <-results; {
		case err == nil:
			wins++
		case errors.Is(err, ErrAlreadyInit):
			losses++
		default:
			t.Fatalf("unexpected init error: %v", err)
		}
	}
	if wins != 1 || losses != 1 {
		t.Fatalf("wins=%d losses=%d, want exactly one winner", wins, losses)
	}
}

func TestEnsureReadyOnTwoReplicasInitsOnceAndBothUnseal(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "unseal.key")
	shared := NewMemoryStore()
	gated := newRendezvousStore(shared, 2)
	a, _ := NewWithStore(gated)
	b, _ := NewWithStore(gated)
	gated.arm()
	restore := keyFileWait
	keyFileWait = 3 * time.Second
	t.Cleanup(func() { keyFileWait = restore })

	errs := make(chan error, 2)
	for _, v := range []*Vault{a, b} {
		go func() { errs <- EnsureReady(v, keyPath, "") }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("EnsureReady: %v", err)
		}
	}
	if a.Sealed() || b.Sealed() {
		t.Fatalf("both replicas must be unsealed: a sealed=%v b sealed=%v", a.Sealed(), b.Sealed())
	}
	if err := a.Put(testVaultKey, map[string]string{"k": "v"}); err != nil {
		t.Fatal(err)
	}
	got, err := b.Get(testVaultKey)
	if err != nil || got["k"] != "v" {
		t.Fatalf("replica B reads %v, %v; want the value A wrote", got, err)
	}
}

// competingRekeyStore makes another replica rekey between this one's read of
// the barrier and its write.
type competingRekeyStore struct {
	VaultStore
	rival func()
	once  sync.Once
}

func (s *competingRekeyStore) ReplaceBarrier(old, enc, meta []byte) (bool, error) {
	s.once.Do(s.rival)
	return s.VaultStore.ReplaceBarrier(old, enc, meta)
}

func TestRekeyLosesToAConcurrentRekeyInsteadOfOverwritingIt(t *testing.T) {
	shared := NewMemoryStore()
	setup, _ := NewWithStore(shared)
	res, err := setup.Init(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	rival, _ := NewWithStore(shared)
	if _, err := rival.Unseal(res.Shares[0]); err != nil {
		t.Fatal(err)
	}
	var rivalShare string
	racing := &competingRekeyStore{VaultStore: shared}
	racing.rival = func() {
		r, err := rival.Rekey(1, 1)
		if err != nil {
			t.Errorf("rival rekey: %v", err)
			return
		}
		rivalShare = r.Shares[0]
	}
	loser, _ := NewWithStore(racing)
	if _, err := loser.Unseal(res.Shares[0]); err != nil {
		t.Fatal(err)
	}

	if _, err := loser.Rekey(1, 1); !errors.Is(err, ErrBarrierChanged) {
		t.Fatalf("Rekey = %v, want ErrBarrierChanged", err)
	}
	third, _ := NewWithStore(shared)
	if _, err := third.Unseal(rivalShare); err != nil {
		t.Fatalf("the share the winning rekey handed out must still open the vault: %v", err)
	}
}

// countingStore counts barrier reads.
type countingStore struct {
	VaultStore
	reads int
}

func (s *countingStore) GetBarrier() ([]byte, []byte, error) {
	s.reads++
	return s.VaultStore.GetBarrier()
}

func TestUnsealReadsTheBarrierOnce(t *testing.T) {
	shared := NewMemoryStore()
	setup, _ := NewWithStore(shared)
	res, err := setup.Init(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	counting := &countingStore{VaultStore: shared}
	v, _ := NewWithStore(counting)
	counting.reads = 0
	if _, err := v.Unseal(res.Shares[0]); err != nil {
		t.Fatal(err)
	}
	// One read for the initialized check is allowed; a second read of meta and
	// barrier separately could straddle another replica's rekey.
	if counting.reads > 2 {
		t.Fatalf("Unseal read the barrier %d times, want the meta and barrier from one read", counting.reads)
	}
}

func TestEnsureReadyLosingTheRaceGivesUpWhenTheWinnerNeverFilesAKey(t *testing.T) {
	shared := NewMemoryStore()
	winner, _ := NewWithStore(shared)
	if _, err := winner.Init(1, 1); err != nil {
		t.Fatal(err)
	}
	loser, _ := NewWithStore(&lateInitStore{VaultStore: shared, blind: 2})
	restore := keyFileWait
	keyFileWait = 100 * time.Millisecond
	t.Cleanup(func() { keyFileWait = restore })

	err := EnsureReady(loser, filepath.Join(t.TempDir(), "unseal.key"), "")
	if err == nil || !loser.Sealed() {
		t.Fatalf("EnsureReady = %v, sealed=%v; want an error and a sealed vault", err, loser.Sealed())
	}
}

func TestEnsureReadyTreatsAnEmptyKeyFileAsMissing(t *testing.T) {
	shared := NewMemoryStore()
	setup, _ := NewWithStore(shared)
	if _, err := setup.Init(1, 1); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "unseal.key")
	if err := os.WriteFile(keyPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	v, _ := NewWithStore(shared)
	if err := EnsureReady(v, keyPath, ""); err == nil {
		t.Fatal("an empty key file must not unseal")
	}
}

func TestWriteKeyFileFailsWhenTheDirectoryIsMissing(t *testing.T) {
	if err := writeKeyFile(filepath.Join(t.TempDir(), "gone", "unseal.key"), "k"); err == nil {
		t.Fatal("want an error")
	}
}

func TestRekeyRefusesInvalidShareCounts(t *testing.T) {
	v := unsealedVault(t)
	for _, c := range [][2]int{{0, 0}, {1, 2}, {3, 0}} {
		if _, err := v.Rekey(c[0], c[1]); err == nil {
			t.Fatalf("Rekey(%d,%d) must be refused", c[0], c[1])
		}
	}
}

// lateInitStore shows "not initialized" to its first `blind` reads.
type lateInitStore struct {
	VaultStore
	blind int
}

func (s *lateInitStore) GetBarrier() ([]byte, []byte, error) {
	if s.blind > 0 {
		s.blind--
		return nil, nil, nil
	}
	return s.VaultStore.GetBarrier()
}

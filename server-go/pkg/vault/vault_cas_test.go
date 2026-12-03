package vault

import (
	"sync"
	"testing"
)

func TestPutIfVersionWritesOnlyWhileTheSecretIsUnchanged(t *testing.T) {
	v := unsealedVault(t)
	if err := v.Put(testVaultKey, map[string]string{"key": "first"}); err != nil {
		t.Fatal(err)
	}
	_, version, err := v.GetVersioned(testVaultKey)
	if err != nil {
		t.Fatal(err)
	}
	won, err := v.PutIfVersion(testVaultKey, version, map[string]string{"key": "second"})
	if err != nil || !won {
		t.Fatalf("first writer: won=%v err=%v", won, err)
	}
	won, err = v.PutIfVersion(testVaultKey, version, map[string]string{"key": "third"})
	if err != nil || won {
		t.Fatalf("stale writer: won=%v err=%v", won, err)
	}
	if got, _ := v.Get(testVaultKey); got["key"] != "second" {
		t.Fatalf("stored = %v", got)
	}
}

func TestPutIfVersionLetsExactlyOneConcurrentWriterIn(t *testing.T) {
	v := unsealedVault(t)
	if err := v.Put(testVaultKey, map[string]string{"key": "start"}); err != nil {
		t.Fatal(err)
	}
	_, version, _ := v.GetVersioned(testVaultKey)
	var wg sync.WaitGroup
	var mu sync.Mutex
	winners := 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			won, err := v.PutIfVersion(testVaultKey, version, map[string]string{"key": "x"})
			if err != nil {
				t.Error(err)
			}
			if won {
				mu.Lock()
				winners++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if winners != 1 {
		t.Fatalf("winners = %d, want 1", winners)
	}
}

func TestPutIfVersionRefusesAMissingSecret(t *testing.T) {
	v := unsealedVault(t)
	won, err := v.PutIfVersion("pki/signing/none", "abc", map[string]string{"key": "x"})
	if err != nil || won {
		t.Fatalf("won=%v err=%v", won, err)
	}
}

// interleavingStore runs hook after every GetSecret returns, to put a rival write between a reader's reads.
type interleavingStore struct {
	VaultStore
	reads int
	hook  func()
}

func (s *interleavingStore) GetSecret(path string) ([]byte, error) {
	data, err := s.VaultStore.GetSecret(path)
	s.reads++
	if s.hook != nil {
		hook := s.hook
		s.hook = nil
		hook()
	}
	return data, err
}

func vaultOver(t *testing.T, store VaultStore) *Vault {
	t.Helper()
	v, err := NewWithStore(store)
	if err != nil {
		t.Fatal(err)
	}
	result, err := v.Init(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Unseal(result.Shares[0]); err != nil {
		t.Fatal(err)
	}
	return v
}

// A rival write between GetVersioned's reads once made it return one write's data under the next write's
// version, so a stale caller won the compare-and-set and overwrote the rival (an emergency rotation).
func TestGetVersionedReadsTheStoreOnceSoDataAndVersionAreOneWrite(t *testing.T) {
	store := &interleavingStore{VaultStore: NewMemoryStore()}
	v := vaultOver(t, store)
	if err := v.Put(testVaultKey, map[string]string{"key": "first"}); err != nil {
		t.Fatal(err)
	}
	store.reads = 0
	store.hook = func() { _ = v.Put(testVaultKey, map[string]string{"key": "rival"}) }

	data, version, err := v.GetVersioned(testVaultKey)
	if err != nil {
		t.Fatal(err)
	}
	if data["key"] != "first" {
		t.Fatalf("data = %v, want the write the version names", data)
	}
	won, err := v.PutIfVersion(testVaultKey, version, map[string]string{"key": "stale"})
	if err != nil || won {
		t.Fatalf("a stale version won over the rival: won=%v err=%v", won, err)
	}
	if got, _ := v.Get(testVaultKey); got["key"] != "rival" {
		t.Fatalf("stored = %v, the rival must stand", got)
	}
}

func TestGetVersionedReadsTheStoreExactlyOnce(t *testing.T) {
	store := &interleavingStore{VaultStore: NewMemoryStore()}
	v := vaultOver(t, store)
	_ = v.Put(testVaultKey, map[string]string{"key": "first"})
	store.reads = 0
	if _, _, err := v.GetVersioned(testVaultKey); err != nil {
		t.Fatal(err)
	}
	if store.reads != 1 {
		t.Fatalf("reads = %d, want 1", store.reads)
	}
}

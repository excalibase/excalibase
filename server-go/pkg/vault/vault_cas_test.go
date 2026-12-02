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

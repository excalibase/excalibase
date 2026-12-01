package handler

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// lateInitStore shows "not initialized" to the first reads, then the truth:
// another replica initialised the vault between this one's check and its write.
type lateInitStore struct {
	vault.VaultStore
	blind atomic.Int32
}

func (s *lateInitStore) GetBarrier() ([]byte, []byte, error) {
	if s.blind.Add(-1) >= 0 {
		return nil, nil, nil
	}
	return s.VaultStore.GetBarrier()
}

func TestVaultInitUnderKMSAnswers400WhenAnotherReplicaInitializedFirst(t *testing.T) {
	shared := vault.NewMemoryStore()
	other, _ := vault.NewWithStore(shared)
	if _, err := other.Init(1, 1); err != nil {
		t.Fatal(err)
	}
	store := &lateInitStore{VaultStore: shared}
	store.blind.Store(2)
	v, _ := vault.NewWithStore(store)
	h := NewVaultHandler(v)
	h.SetUnsealKMS(prefixEncrypter{}, "arn:aws:kms:eu-west-1:1:key/k")
	store.blind.Store(2)

	if w := postVault(h.Init, `{"shares":1,"threshold":1}`); w.Code != http.StatusBadRequest {
		t.Fatalf("init lost to another replica: %d %s, want 400 already initialized", w.Code, w.Body)
	}
}

// rivalRekeyStore makes another replica rekey between this one's read and write.
type rivalRekeyStore struct {
	vault.VaultStore
	rival func()
}

func (s *rivalRekeyStore) ReplaceBarrier(old, enc, meta []byte) (bool, error) {
	s.rival()
	return s.VaultStore.ReplaceBarrier(old, enc, meta)
}

func TestVaultRekeyAnswers409WhenAnotherReplicaRekeyedFirst(t *testing.T) {
	shared := vault.NewMemoryStore()
	setup, _ := vault.NewWithStore(shared)
	res, err := setup.Init(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	rival, _ := vault.NewWithStore(shared)
	if _, err := rival.Unseal(res.Shares[0]); err != nil {
		t.Fatal(err)
	}
	store := &rivalRekeyStore{VaultStore: shared, rival: func() {
		if _, err := rival.Rekey(1, 1); err != nil {
			t.Error(err)
		}
	}}
	v, _ := vault.NewWithStore(store)
	if _, err := v.Unseal(res.Shares[0]); err != nil {
		t.Fatal(err)
	}
	h := NewVaultHandler(v)

	if w := postVault(h.Rekey, `{"shares":1,"threshold":1}`); w.Code != http.StatusConflict {
		t.Fatalf("rekey lost to another replica: %d %s, want 409", w.Code, w.Body)
	}
}

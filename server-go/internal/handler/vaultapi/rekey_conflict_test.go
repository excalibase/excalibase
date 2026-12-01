package vaultapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/pkg/vault"
)

type rivalRekeyStore struct {
	vault.VaultStore
	rival func()
}

func (s *rivalRekeyStore) ReplaceBarrier(old, enc, meta []byte) (bool, error) {
	s.rival()
	return s.VaultStore.ReplaceBarrier(old, enc, meta)
}

func TestRekeyAnswers409WhenAnotherReplicaRekeyedFirst(t *testing.T) {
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
	v, _ := vault.NewWithStore(&rivalRekeyStore{VaultStore: shared, rival: func() {
		if _, err := rival.Rekey(1, 1); err != nil {
			t.Error(err)
		}
	}})
	if _, err := v.Unseal(res.Shares[0]); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	NewVaultHandler(v).Rekey(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"shares":1,"threshold":1}`)))
	if w.Code != http.StatusConflict {
		t.Fatalf("rekey = %d %s, want 409", w.Code, w.Body)
	}
}

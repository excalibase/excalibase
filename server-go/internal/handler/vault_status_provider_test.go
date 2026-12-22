package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// How the platform's secret store is unsealed is the operator's business. Only a screen that cannot
// work without it learns it: the setup page of a store not yet initialized, and a sealed store's unseal page (EXC-1070).
func statusOfAnInitializedVault(t *testing.T, sealed bool, user *domain.User) map[string]any {
	t.Helper()
	h, v := kmsVaultHandler(t, prefixEncrypter{})
	h.SetUnsealProvider(statusProvider)
	if _, err := v.Init(1, 1); err != nil {
		t.Fatal(err)
	}
	if sealed {
		v.Seal()
	}
	req := httptest.NewRequest(http.MethodGet, vaultStatusPath, nil)
	ctx := req.Context()
	if user != nil {
		ctx = auth.SetToken(auth.SetUser(ctx, user), &domain.AccessToken{Scopes: auth.ScopeSession})
	}
	w := httptest.NewRecorder()
	h.Status(w, req.WithContext(ctx))
	var body map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestAnUnsealedVaultDoesNotTellACustomerHowItIsUnsealed(t *testing.T) {
	customer := &domain.User{ID: "u", Role: "user", Active: true}
	for name, user := range map[string]*domain.User{"anonymous": nil, "customer": customer} {
		if body := statusOfAnInitializedVault(t, false, user); body[keyUnsealMethod] != nil {
			t.Errorf("%s reads how the vault is unsealed: %v", name, body)
		}
	}
}

func TestASealedVaultStillTellsItsUnsealPageHowToUnseal(t *testing.T) {
	if body := statusOfAnInitializedVault(t, true, nil); body[keyUnsealMethod] != statusProvider {
		t.Fatalf("the unseal page needs the kind while the vault is sealed: %v", body)
	}
}

func TestAnUnsealedVaultStillTellsAPlatformAdminHowItIsUnsealed(t *testing.T) {
	admin := &domain.User{ID: "a", Role: "platform_admin", Active: true}
	if body := statusOfAnInitializedVault(t, false, admin); body[keyUnsealMethod] != statusProvider {
		t.Fatalf("an admin reads the kind: %v", body)
	}
}

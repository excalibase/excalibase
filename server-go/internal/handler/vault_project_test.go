package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/pkg/vault"
	"github.com/go-chi/chi/v5"
)

func projectNames(h *VaultHandler, projectID string) (int, string) {
	r := chi.NewRouter()
	r.Get("/{projectId}/secrets", h.ListProjectSecretNames)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/"+projectID+"/secrets", nil))
	return w.Code, strings.TrimSpace(w.Body.String())
}

func TestListProjectSecretNames_AnswersNamesOnly(t *testing.T) {
	h := vaultScopeHandler(t)
	own := "projects/" + vaultProjectA + "/apps/app1/env/API_KEY"
	if err := h.v.Put(own, map[string]string{"password": "s3cr3t"}); err != nil {
		t.Fatal(err)
	}
	code, body := projectNames(h, vaultProjectA)
	if code != http.StatusOK || !strings.Contains(body, own) {
		t.Fatalf("got %d (%s)", code, body)
	}
	if strings.Contains(body, "password") {
		t.Errorf("a value left the vault: %s", body)
	}
}

func TestListProjectSecretNames_AProjectWithNoneAnswersAnEmptyList(t *testing.T) {
	code, body := projectNames(vaultScopeHandler(t), "proj-empty")
	if code != http.StatusOK || body != `{"paths":[]}` {
		t.Fatalf("got %d (%s)", code, body)
	}
}

// A sealed vault is said to be sealed, never answered as a project with no secrets.
func TestListProjectSecretNames_ASealedVaultIsNotAnEmptyList(t *testing.T) {
	sealed, err := vault.NewWithStore(vault.NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sealed.Close() })
	code, body := projectNames(NewVaultHandler(sealed), vaultProjectA)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("got %d (%s), want 503", code, body)
	}
}

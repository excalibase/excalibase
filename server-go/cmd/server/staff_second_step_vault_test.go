package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// sealedVaultRouter is the cloud matrix router over a vault that starts sealed (manual unseal), with the
// platform admin held at enrolment. It answers the share that unseals the vault.
func sealedVaultRouter(t *testing.T) (http.Handler, callers, *vault.Vault, string) {
	t.Helper()
	sealed, err := vault.NewWithStore(vault.NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	result, err := sealed.Init(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	sealed.Seal()
	router, _, admins, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "cloud"}, func(d *handlerDeps, platform *fakePlatform) {
		d.vaultHandler = handler.NewVaultHandler(sealed)
		platform.noSecondStep = map[string]bool{matrixAdminID: true}
	})
	return router, admins, sealed, result.Shares[0]
}

func staffPost(router http.Handler, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// EXC-990: enrolment stores its secret in the vault, so a held admin must still be able to unseal it,
// or a vault that starts sealed locks every staff account out for good.
func TestHeldAdminCanUnsealAVaultThatStartedSealed(t *testing.T) {
	router, admins, sealed, share := sealedVaultRouter(t)
	session := admins[callerAdminSession]

	w := staffPost(router, "/api/vault/unseal", session, `{"share":"`+share+`"}`)
	if w.Code != http.StatusOK || sealed.Sealed() {
		t.Fatalf("a held admin must be able to unseal: %d %s sealed=%v", w.Code, w.Body.String(), sealed.Sealed())
	}
	for _, path := range []string{"/api/vault/seal", "/api/vault/rekey"} {
		if w := staffPost(router, path, session, `{}`); !heldAtEnrolment(w) {
			t.Fatalf("%s is not unsealing and stays held: %d %s", path, w.Code, w.Body.String())
		}
	}
	if w := staffCall(router, http.MethodGet, staffOnlyPath, session); !heldAtEnrolment(w) {
		t.Fatalf("unsealing opens nothing else: %d %s", w.Code, w.Body.String())
	}
}

// EXC-990: a public route takes no credential, so a held admin's leftover cookie must not turn it into a 403.
func TestHeldAdminCookieDoesNotBreakPublicRoutes(t *testing.T) {
	router, admins, _, _ := sealedVaultRouter(t)
	for _, path := range []string{"/api/vault/status", "/api/setup/status", "/api/auth/setup-status", "/api/auth/oauth/providers", "/readyz", "/healthz"} {
		w := staffCall(router, http.MethodGet, path, admins[callerAdminSession])
		if heldAtEnrolment(w) {
			t.Fatalf("public %s refused a held admin: %d %s", path, w.Code, w.Body.String())
		}
	}
	w := staffCall(router, http.MethodGet, "/api/vault/status", admins[callerAdminSession])
	var status map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &status)
	if w.Code != http.StatusOK || status["sealed"] != true {
		t.Fatalf("the set-up screens read the vault state: %d %s", w.Code, w.Body.String())
	}
}

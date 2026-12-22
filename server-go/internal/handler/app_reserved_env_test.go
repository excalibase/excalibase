package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func TestAppSecret_RefusesAReservedNameBeforeTheVaultIsWritten(t *testing.T) {
	store, vault := newFakeAppStore(), newFakeVault()
	seedSecretApp(t, store)
	r := appSurfaceRouter(store, NewAppSecretHandler(store, vault), newFakeAppDeployer())

	w := putSecret(r, secretTestApp, "LD_PRELOAD", valueBody(secretTestValue))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "LD_PRELOAD") {
		t.Fatalf("status %d: %s, want 400 naming the variable", w.Code, w.Body.String())
	}
	if len(vault.data) != 0 {
		t.Fatalf("vault = %v, want nothing written", vault.data)
	}
}

func TestAppSecret_RotatesAReservedNameTheAppAlreadyHolds(t *testing.T) {
	store, vault := newFakeAppStore(), newFakeVault()
	seedSecretApp(t, store)
	app := store.apps[appKey(appTestProject, secretTestApp)]
	ref := apphost.AppSecretRef(appTestProject, secretTestApp, "LD_PRELOAD")
	app.Env = []apphost.EnvVar{{Name: "LD_PRELOAD", Kind: apphost.KindSecret, Secret: &ref}}
	store.apps[appKey(appTestProject, secretTestApp)] = app
	r := appSurfaceRouter(store, NewAppSecretHandler(store, vault), newFakeAppDeployer())

	if w := putSecret(r, secretTestApp, "LD_PRELOAD", valueBody("next")); w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

func TestAppCreateAndUpdate_RefuseAReservedVariableName(t *testing.T) {
	r, store := setupAppRouter(t)
	loader := []map[string]any{{"name": "LD_AUDIT", "kind": "literal", "value": "/tmp/x.so"}}
	body := validAppBody()
	body["env"] = loader
	base := "/api/projects/" + appTestProject + "/apps/"
	w := doAppRequest(t, r, http.MethodPost, base, body)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "LD_AUDIT") {
		t.Fatalf("create: %d %s, want 400 naming the variable", w.Code, w.Body.String())
	}
	if len(store.apps) != 0 {
		t.Fatalf("a refused create stored %d apps", len(store.apps))
	}
	app := createAppForTest(t, r)
	w = doAppRequest(t, r, http.MethodPatch, base+app.ID, map[string]any{"env": loader})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "LD_AUDIT") {
		t.Fatalf("update: %d %s, want 400 naming the variable", w.Code, w.Body.String())
	}
}

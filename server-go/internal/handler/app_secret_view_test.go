package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// The vault path of a secret is the platform's own; the customer sees that a secret is held (EXC-1070).
func TestAnAppAnswerNeverNamesTheVaultPathOfASecret(t *testing.T) {
	store, vault := newFakeAppStore(), newFakeVault()
	seedSecretApp(t, store)
	r := appSurfaceRouter(store, NewAppSecretHandler(store, vault), newFakeAppDeployer())
	if w := putSecret(r, secretTestApp, "API_KEY", valueBody(secretTestValue)); w.Code != http.StatusOK {
		t.Fatalf("set: %d %s", w.Code, w.Body)
	}

	for _, path := range []string{secretsBasePath + secretTestApp + "/", secretsBasePath} {
		w := doAppRequest(t, r, http.MethodGet, path, nil)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(body, `"secret":{"key":"`+apphost.AppSecretValueKey+`"}`) {
			t.Fatalf("GET %s must still say a secret is held: %d %s", path, w.Code, body)
		}
		if strings.Contains(body, "projects/"+appTestProject) || strings.Contains(body, `"path"`) {
			t.Errorf("GET %s names the vault path: %s", path, body)
		}
	}
	app, _ := store.Get(appTestProject, secretTestApp)
	if got := app.Env[len(app.Env)-1].Secret; got == nil || *got != apphost.AppSecretRef(appTestProject, secretTestApp, "API_KEY") {
		t.Errorf("the stored app keeps its path, got %+v", got)
	}
}

// An edit sends back what it read, so the stored path is kept for a secret of the same name only.
func TestAnEditKeepsASecretItReadWithoutItsPath(t *testing.T) {
	r, store := setupAppRouter(t)
	created := createAppForTest(t, r)
	own := apphost.AppSecretRef(appTestProject, created.ID, "MODE")
	path := "/api/projects/" + appTestProject + "/apps/" + created.ID + "/"
	secretVar := func(name string) map[string]any {
		return map[string]any{"env": []map[string]any{{"name": name, "kind": "secret", "secret": map[string]any{"key": own.Key}}}}
	}
	stored, _ := store.Get(appTestProject, created.ID)
	stored.Env = []apphost.EnvVar{{Name: "MODE", Kind: apphost.KindSecret, Secret: &own}}
	if err := store.Update(stored, stored.Version); err != nil {
		t.Fatal(err)
	}

	w := doAppRequestWithVersion(t, r, http.MethodPatch, path, secretVar("MODE"), stored.Version)
	if w.Code != http.StatusOK {
		t.Fatalf("keep: %d %s", w.Code, w.Body)
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || strings.Contains(string(answer["env"]), `"path"`) {
		t.Errorf("the edit's answer names the vault path: %s", w.Body)
	}
	kept, _ := store.Get(appTestProject, created.ID)
	if got := kept.Env[0].Secret; got == nil || *got != own {
		t.Fatalf("stored secret = %+v, want %+v", got, own)
	}

	if w := doAppRequestWithVersion(t, r, http.MethodPatch, path, secretVar("OTHER"), kept.Version); w.Code != http.StatusBadRequest {
		t.Errorf("a name with no stored value must be refused: %d %s", w.Code, w.Body)
	}
}

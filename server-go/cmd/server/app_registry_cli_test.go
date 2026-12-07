package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/testutil/appregistrytest"
)

// uploadLocation is where the fake sends every upload: fixed, never taken from the request.
var uploadLocation = "/v2/" + appregistry.SelfCheckRepository + "/blobs/uploads/u1?state=x"

// probeRegistry is a registry that keeps one repository's pushes; refuse makes it answer 401 to everything.
type probeRegistry struct {
	mu        sync.Mutex
	manifests map[string][]byte
	refuse    bool
}

func (p *probeRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/v2/"+appregistry.SelfCheckRepository+"/")
	switch {
	case p.refuse || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "):
		w.WriteHeader(http.StatusUnauthorized)
	case r.Method == http.MethodPost:
		w.Header().Set("Location", uploadLocation)
		w.WriteHeader(http.StatusAccepted)
	case r.Method == http.MethodPut && strings.HasPrefix(path, "manifests/"):
		p.manifests[strings.TrimPrefix(path, "manifests/")], _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodPut:
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodGet && len(p.manifests) == 1:
		for _, body := range p.manifests {
			_, _ = w.Write(body)
		}
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusAccepted)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func probeRegistryConfig(t *testing.T, refuse bool) config.AppRegistryConfig {
	t.Helper()
	server := httptest.NewServer(&probeRegistry{manifests: map[string][]byte{}, refuse: refuse})
	t.Cleanup(server.Close)
	return config.AppRegistryConfig{Host: appregistrytest.Host, URL: server.URL, TokenKeyPEM: appregistrytest.KeyPEM(t)}
}

func runRegistryCLI(registry config.AppRegistryConfig, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := runAppRegistryCLI(context.Background(), registry, args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// EXC-677: the one-shot beside a single host's registry makes its key with the release's own binary.
func TestAppRegistryCLI_KeysMakesTheKeyAndItsPublicHalf(t *testing.T) {
	dir := t.TempDir()
	keyPath, publicPath := filepath.Join(dir, "token.key"), filepath.Join(dir, "token.pub")
	code, out, errOut := runRegistryCLI(config.AppRegistryConfig{}, "keys", keyPath, publicPath)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appregistry.NewIssuer(raw, appregistrytest.Host); err != nil {
		t.Errorf("the key does not sign: %v", err)
	}
	public, _ := os.ReadFile(publicPath)
	if !strings.Contains(string(public), "PUBLIC KEY") {
		t.Errorf("no public half: %q", public)
	}
	if strings.Contains(out+errOut, "PRIVATE KEY") {
		t.Error("the key was printed")
	}
}

func TestAppRegistryCLI_KeysFailsOnAKeyItCannotRead(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "token.key")
	if err := os.WriteFile(keyPath, []byte("not a key"), 0o400); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runRegistryCLI(config.AppRegistryConfig{}, "keys", keyPath, filepath.Join(dir, "token.pub"))
	if code != 1 || !strings.Contains(errOut, keyPath) {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestAppRegistryCLI_CheckPushesAndReadsBackThroughTheInstallsOwnSettings(t *testing.T) {
	code, out, errOut := runRegistryCLI(probeRegistryConfig(t, false), "check")
	if code != 0 || !strings.Contains(out, "sha256:") {
		t.Fatalf("exit %d: out %q err %q", code, out, errOut)
	}
}

func TestAppRegistryCLI_CheckFailsWhereTheRegistryRefuses(t *testing.T) {
	code, _, errOut := runRegistryCLI(probeRegistryConfig(t, true), "check")
	if code != 1 || !strings.Contains(errOut, "push the probe image") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestAppRegistryCLI_CheckNamesWhatAnInstallWithoutARegistryLacks(t *testing.T) {
	cases := map[string]config.AppRegistryConfig{
		"APP_REGISTRY_HOST":           {},
		"APP_REGISTRY_TOKEN_KEY_FILE": {Host: appregistrytest.Host, URL: "http://app-registry:5000"},
		"APP_REGISTRY_URL":            {Host: appregistrytest.Host, TokenKeyPEM: appregistrytest.KeyPEM(t)},
	}
	for setting, registry := range cases {
		code, _, errOut := runRegistryCLI(registry, "check")
		if code != 1 || !strings.Contains(errOut, setting) {
			t.Errorf("%s: exit %d: %s", setting, code, errOut)
		}
	}
}

func TestAppRegistryCLI_UsageOnAnythingElse(t *testing.T) {
	for _, args := range [][]string{nil, {"keys"}, {"keys", "one"}, {"check", "extra"}, {"mint"}} {
		code, _, errOut := runRegistryCLI(config.AppRegistryConfig{}, args...)
		if code != 2 || !strings.Contains(errOut, "usage:") {
			t.Errorf("%v: exit %d: %s", args, code, errOut)
		}
	}
}

func TestHelpNamesTheAppRegistryCommand(t *testing.T) {
	if !strings.Contains(helpText(), "app-registry") {
		t.Error("help does not name app-registry")
	}
}

func TestAppRegistryCLI_CheckSaysWhyItCannotStart(t *testing.T) {
	badKey := probeRegistryConfig(t, false)
	badKey.TokenKeyPEM = []byte("not a key")
	code, _, errOut := runRegistryCLI(badKey, "check")
	if code != 1 || errOut == "" || strings.Contains(errOut, "sha256:") {
		t.Errorf("a key that does not parse: exit %d: %s", code, errOut)
	}
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	code, _, errOut = runRegistryCLI(probeRegistryConfig(t, false), "check")
	if code != 1 || !strings.Contains(errOut, "missing") {
		t.Errorf("no scratch directory: exit %d: %s", code, errOut)
	}
}

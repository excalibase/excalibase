package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

func TestLoadAppRegistry_ReadsTheHostAndTheKeyFile(t *testing.T) {
	key := filepath.Join(t.TempDir(), "token.key")
	if err := os.WriteFile(key, []byte("-----BEGIN PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_REGISTRY_HOST", " registry.excalibase.internal ")
	t.Setenv("APP_REGISTRY_TOKEN_KEY_FILE", key)
	t.Setenv("APP_REGISTRY_ALIASES", " Zot.Excalibase.svc.cluster.local, 10.43.200.10 ,")
	t.Setenv("APP_REGISTRY_URL", " http://app-registry.ns.svc:5000 ")
	registry := loadAppRegistry()
	if len(registry.Aliases) != 2 || registry.Aliases[0] != "zot.excalibase.svc.cluster.local" || registry.URL != "http://app-registry.ns.svc:5000" {
		t.Errorf("aliases %v", registry.Aliases)
	}
	if registry.Host != "registry.excalibase.internal" || !strings.HasPrefix(string(registry.TokenKeyPEM), "-----BEGIN") {
		t.Fatalf("%+v", registry)
	}
	if err := (AppConfig{AppTmpPercent: 25, AppRegistry: registry}).validateAppRegistry(); err != nil {
		t.Fatal(err)
	}
}

// EXC-677: a single host runs the same registry beside provisioning, so its host, key and URL are taken there too.
func TestValidateAppRegistry_SingleHostTakesARegistry(t *testing.T) {
	registry := AppRegistryConfig{Host: "registry.excalibase.internal", Aliases: []string{"app-registry"}, URL: "http://app-registry:5000", TokenKeyPEM: []byte("k")}
	if err := (AppConfig{AppTmpPercent: 25, ProvisionerMode: "docker", AppRegistry: registry}).validateAppRegistry(); err != nil {
		t.Errorf("single host, builds off: %v", err)
	}
	on := []features.Feature{}
	if err := (AppConfig{AppTmpPercent: 25, ProvisionerMode: "docker", DarkFeatures: on, AppRegistry: registry}).validateAppRegistry(); err != nil {
		t.Errorf("single host, builds on: %v", err)
	}
}

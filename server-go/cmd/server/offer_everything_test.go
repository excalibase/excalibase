package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// offerEverything gives the settings every configured feature needs, so the router and the MCP catalogue
// carry every route and tool an install with all of them would.
func offerEverything(t *testing.T, cfg *config.AppConfig) {
	t.Helper()
	holdEnv(t, "SERVERLESS_WAKER_INGRESS", "cilium")
	cfg.ProvisionerMode = "k8s"
	cfg.DBEdgeDatapath = config.DBEdgeDatapathCilium
	cfg.SitesEnabled, cfg.SitesGitBuildsEnabled = true, true
	cfg.Sites = config.SitesConfig{AccountID: "a", APIToken: "t", DispatchNamespace: "n", BaseDomain: "example.app", HostsKVNamespaceID: "kv"}
	cfg.AppRegistry = config.AppRegistryConfig{Host: "registry.example.test", URL: "http://registry.example.test:5000", TokenKeyPEM: []byte("key")}
}

// offeringEverything returns cfg with every configured feature offered.
func offeringEverything(t *testing.T, cfg config.AppConfig) config.AppConfig {
	t.Helper()
	offerEverything(t, &cfg)
	return cfg
}

// dropAccessKeys removes the access keys a person holds, so the cap on how many are active does not decide a test.
func dropAccessKeys(tokens *fakestore.Tokens) {
	for hash, token := range tokens.ByHash {
		if token.IsAccessKey() {
			delete(tokens.ByHash, hash)
		}
	}
}

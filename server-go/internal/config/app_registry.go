package config

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

// AppRegistryConfig is the platform's own registry for git-built images
// (EXC-540): the host images name, and the key that signs its tokens.
type AppRegistryConfig struct {
	Host string
	// Aliases are the other names that reach the same registry (its Service's DNS names, its ClusterIP).
	Aliases []string
	// URL is the registry's address beside provisioning (in the cluster, or on a single host's registry network), for its own calls (the sweep, the push).
	URL         string
	TokenKeyPEM []byte
	keyErr      error
	keyFile     string
}

func loadAppRegistry() AppRegistryConfig {
	registry := AppRegistryConfig{
		Host:    strings.ToLower(strings.TrimSpace(os.Getenv("APP_REGISTRY_HOST"))),
		keyFile: strings.TrimSpace(os.Getenv("APP_REGISTRY_TOKEN_KEY_FILE")),
		URL:     strings.TrimSpace(os.Getenv("APP_REGISTRY_URL")),
	}
	for _, alias := range strings.Split(os.Getenv("APP_REGISTRY_ALIASES"), ",") {
		if alias = strings.ToLower(strings.TrimSpace(alias)); alias != "" {
			registry.Aliases = append(registry.Aliases, alias)
		}
	}
	if registry.keyFile != "" {
		registry.TokenKeyPEM, registry.keyErr = os.ReadFile(registry.keyFile)
	}
	return registry
}

func (c AppConfig) validateAppRegistry() error {
	registry := c.AppRegistry
	if registry.Host == "" {
		// Without its registry (init.sh --app-registry on a single host) git builds of apps are not offered.
		return nil
	}
	for _, name := range append([]string{registry.Host}, registry.Aliases...) {
		if dockerHubHosts[name] || registryHost.FindStringSubmatch(name) == nil {
			return fmt.Errorf("APP_REGISTRY_HOST / APP_REGISTRY_ALIASES: %q is not a registry host the platform can own", name)
		}
		if slices.Contains(c.AppLocalRegistries, name) {
			return fmt.Errorf("APP_REGISTRY_HOST / APP_REGISTRY_ALIASES: %q is also in APP_LOCAL_REGISTRIES; an operator's registry is never the platform's", name)
		}
	}
	if registry.keyErr != nil {
		return fmt.Errorf("APP_REGISTRY_TOKEN_KEY_FILE: %w", registry.keyErr)
	}
	return nil
}

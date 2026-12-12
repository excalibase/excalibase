package config

import (
	"context"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// Self-delete destroys data, so it ships off and is the same on Kubernetes and a single host (EXC-989).
func TestDarkFeatures_AccountDeleteIsOffByDefaultOnEveryInstall(t *testing.T) {
	if got := featureEnv[features.AccountDelete]; got != "FEATURE_ACCOUNTDELETE" {
		t.Fatalf("variable = %q", got)
	}
	t.Setenv("FEATURE_ACCOUNTDELETE", "")
	if slices.Contains(loadDarkFeatures(), features.AccountDelete) {
		t.Fatal("on without being switched on")
	}
	t.Setenv("FEATURE_ACCOUNTDELETE", "true")
	for _, mode := range []string{"k8s", "docker"} {
		cfg := AppConfig{DarkFeatures: loadDarkFeatures(), ProvisionerMode: mode}
		if !cfg.Features().Enabled(context.Background(), features.AccountDelete) {
			t.Fatalf("not on in %s mode when switched on", mode)
		}
	}
}

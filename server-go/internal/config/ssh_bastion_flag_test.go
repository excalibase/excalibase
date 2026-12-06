package config

import (
	"context"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

func TestDarkFeatures_SSHBastionIsKubernetesOnlyAndOffByDefault(t *testing.T) {
	if got := featureEnv[features.SSHBastion]; got != "FEATURE_SSHBASTION" {
		t.Fatalf("variable = %q", got)
	}
	t.Setenv("FEATURE_SSHBASTION", "")
	if slices.Contains(loadDarkFeatures(), features.SSHBastion) {
		t.Fatal("on without being switched on")
	}
	t.Setenv("FEATURE_SSHBASTION", "true")
	cfg := AppConfig{DarkFeatures: loadDarkFeatures(), ProvisionerMode: "k8s"}
	if !cfg.Features().Enabled(context.Background(), features.SSHBastion) {
		t.Fatal("not on in Kubernetes mode when switched on")
	}
	cfg.ProvisionerMode = "docker"
	if cfg.Features().Enabled(context.Background(), features.SSHBastion) {
		t.Fatal("on for a single host, where v1 ships no bastion")
	}
}

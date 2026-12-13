package config

import (
	"context"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-994: the warm pool fences CNPG instance pods, which a single host does not run.
func TestDarkFeatures_ServerlessWarmPoolIsKubernetesOnlyAndOffByDefault(t *testing.T) {
	if got := featureEnv[features.ServerlessWarmPool]; got != "FEATURE_SERVERLESSWARMPOOL" {
		t.Fatalf("variable = %q", got)
	}
	t.Setenv("FEATURE_SERVERLESSWARMPOOL", "")
	if slices.Contains(loadDarkFeatures(), features.ServerlessWarmPool) {
		t.Fatal("on without being switched on")
	}
	t.Setenv("FEATURE_SERVERLESSWARMPOOL", "true")
	cfg := AppConfig{DarkFeatures: loadDarkFeatures(), ProvisionerMode: "k8s"}
	if !cfg.Features().Enabled(context.Background(), features.ServerlessWarmPool) {
		t.Fatal("not on in Kubernetes mode when switched on")
	}
	cfg.ProvisionerMode = "docker"
	if cfg.Features().Enabled(context.Background(), features.ServerlessWarmPool) {
		t.Fatal("on for a single host, which runs no CNPG pods to keep warm")
	}
}

func TestServerlessWakerIngressReadsItsEnv(t *testing.T) {
	t.Setenv("SERVERLESS_WAKER_INGRESS", "")
	if got := ServerlessWakerIngress(); got != "" {
		t.Fatalf("unset reads %q", got)
	}
	t.Setenv("SERVERLESS_WAKER_INGRESS", "cilium")
	if got := ServerlessWakerIngress(); got != "cilium" {
		t.Fatalf("set reads %q", got)
	}
}

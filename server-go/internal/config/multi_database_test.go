package config

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

func TestMultiDatabaseIsOffByDefaultAndReadFromItsVariable(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	if Load().Features().Enabled(context.Background(), features.MultiDatabase) {
		t.Error("FEATURE_MULTI_DATABASE is on with nothing set")
	}
	t.Setenv("FEATURE_MULTI_DATABASE", "true")
	if !Load().Features().Enabled(context.Background(), features.MultiDatabase) {
		t.Error("FEATURE_MULTI_DATABASE=true did not turn it on")
	}
	if got := featureEnv[features.MultiDatabase]; got != "FEATURE_MULTI_DATABASE" {
		t.Errorf("variable = %q", got)
	}
}

func TestCheckMultiDatabaseRefusesTheFlagOnlyOnASingleHost(t *testing.T) {
	on := []features.Feature{features.MultiDatabase}
	if err := (AppConfig{ProvisionerMode: "k8s", DarkFeatures: on}).CheckMultiDatabase(); err != nil {
		t.Errorf("k8s: refused, but each database has a fenced namespace of its own: %v", err)
	}
	if err := (AppConfig{ProvisionerMode: "docker", DarkFeatures: on}).CheckMultiDatabase(); err == nil {
		t.Error("docker: the flag was accepted with no per-database network on a single host")
	}
	if err := (AppConfig{ProvisionerMode: "docker"}).CheckMultiDatabase(); err != nil {
		t.Errorf("docker: refused with the flag off: %v", err)
	}
}

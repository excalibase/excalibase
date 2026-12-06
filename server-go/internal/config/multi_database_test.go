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

func TestCheckMultiDatabaseRefusesTheFlagWhileItsLifecycleIsMissing(t *testing.T) {
	if err := (AppConfig{}).CheckMultiDatabase(); err != nil {
		t.Errorf("refused with the flag off: %v", err)
	}
	if err := (AppConfig{DarkFeatures: []features.Feature{features.MultiDatabase}}).CheckMultiDatabase(); err == nil {
		t.Error("the flag was accepted")
	}
}

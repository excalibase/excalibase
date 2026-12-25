package config

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-296: workflows ship dark on both install types; only "true" turns them on.
func TestWorkflowsFlag_OffUntilChosen(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	for value, want := range map[string]bool{"": false, "false": false, "true": true} {
		t.Setenv("FEATURE_WORKFLOWS", value)
		cfg := Load()
		for _, mode := range []string{"kubernetes", "docker"} {
			cfg.ProvisionerMode = mode
			if got := cfg.Features().Enabled(context.Background(), features.Workflows); got != want {
				t.Errorf("FEATURE_WORKFLOWS=%q on %s: enabled=%v, want %v", value, mode, got, want)
			}
		}
	}
}

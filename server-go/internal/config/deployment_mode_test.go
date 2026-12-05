package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

// The mode decides whether /api/admin is served on every host: a value nothing recognises must stop the
// boot, never run as self-hosted.
func TestValidate_DeploymentModeIsExactlyOneOfTheTwoNames(t *testing.T) {
	for _, mode := range []string{"selfhosted", "cloud", ""} {
		cfg := AppConfig{AppTmpPercent: 25, DeploymentMode: mode}
		if err := cfg.Validate(); err != nil {
			t.Errorf("mode %q: %v", mode, err)
		}
	}
	for _, mode := range []string{"Cloud", "CLOUD", "cloud ", " cloud", "cloud\n", "selfhosted ", "SelfHosted", "self-hosted", "cloudd", "prod", emptyModeSet} {
		cfg := AppConfig{AppTmpPercent: 25, DeploymentMode: mode}
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "DEPLOYMENT_MODE") {
			t.Errorf("mode %q: got %v, want a DEPLOYMENT_MODE refusal", mode, err)
		}
	}
}

func TestIsCloudIsTrueOnlyForTheExactName(t *testing.T) {
	for mode, want := range map[string]bool{"cloud": true, "selfhosted": false, "": false, "Cloud": false, "cloud ": false, "prod": false} {
		if got := (AppConfig{DeploymentMode: mode}).IsCloud(); got != want {
			t.Errorf("IsCloud(%q) = %v, want %v", mode, got, want)
		}
	}
}

func TestLoad_DeploymentModeDefaultsToSelfHostedOnlyWhenTheVariableIsUnset(t *testing.T) {
	t.Setenv("DEPLOYMENT_MODE", "cloud")
	if got := Load().DeploymentMode; got != "cloud" {
		t.Fatalf("set to cloud: %q", got)
	}
	unsetEnv(t, "DEPLOYMENT_MODE")
	if got := Load().DeploymentMode; got != "selfhosted" {
		t.Fatalf("unset: %q, want selfhosted", got)
	}
}

func TestLoad_ASetButEmptyOrMisspelledModeIsRefusedNotDefaulted(t *testing.T) {
	for _, value := range []string{"", " ", "Cloud", "cloud "} {
		t.Setenv("DEPLOYMENT_MODE", value)
		cfg := Load()
		cfg.AppTmpPercent = 25
		if err := cfg.Validate(); err == nil {
			t.Errorf("DEPLOYMENT_MODE=%q: Validate accepted it (mode %q)", value, cfg.DeploymentMode)
		}
	}
}

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
}

func TestLoad_TheSigningKeyAccessTTLIsFlooredAtAMinuteAndDefaultsToAnHour(t *testing.T) {
	for value, want := range map[string]time.Duration{"": time.Hour, "900": 15 * time.Minute, "10": time.Minute, "0": time.Minute, "-5": time.Minute, "7200": 2 * time.Hour} {
		if value == "" {
			unsetEnv(t, "SIGNING_KEY_ACCESS_TTL_SECONDS")
		} else {
			t.Setenv("SIGNING_KEY_ACCESS_TTL_SECONDS", value)
		}
		if got := Load().SigningKeyAccessTTL; got != want {
			t.Errorf("SIGNING_KEY_ACCESS_TTL_SECONDS=%q: %v, want %v", value, got, want)
		}
	}
}

package config

import "testing"

func TestLoad_SupportContactDefaultsAndOverrides(t *testing.T) {
	t.Setenv("SUPPORT_EMAIL", "")
	t.Setenv("ACCEPTABLE_USE_URL", "")
	cfg := Load()
	if cfg.SupportEmail != "support@excalibase.io" {
		t.Errorf("default support address = %q", cfg.SupportEmail)
	}
	if cfg.AcceptableUseURL != "https://excalibase.io/acceptable-use" {
		t.Errorf("default policy url = %q", cfg.AcceptableUseURL)
	}
	t.Setenv("SUPPORT_EMAIL", "help@example.test")
	t.Setenv("ACCEPTABLE_USE_URL", "https://example.test/aup")
	cfg = Load()
	if cfg.SupportEmail != "help@example.test" || cfg.AcceptableUseURL != "https://example.test/aup" {
		t.Errorf("overrides not read: %q %q", cfg.SupportEmail, cfg.AcceptableUseURL)
	}
}

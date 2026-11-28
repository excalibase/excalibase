package config

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func clearFreeLimitsEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CORS_ORIGINS", "https://app.test")
	for _, plan := range []string{"FREE", "STANDARD"} {
		t.Setenv("FREELIMITS_"+plan+"_EGRESS_BPS", "")
		t.Setenv("FREELIMITS_"+plan+"_DENY_WEBSOCKET", "")
	}
}

func TestFreeLimitsDefaults(t *testing.T) {
	clearFreeLimitsEnv(t)
	got := Load().FreeLimits
	if got.Free.EgressBitsPerSecond != 1_000_000 || got.Free.DenyWebSocket {
		t.Errorf("free %+v: about 1 Mbit/s, WebSockets allowed", got.Free)
	}
	if got.Standard != (PlanLimits{}) {
		t.Errorf("standard %+v: a paid plan has no cap", got.Standard)
	}
	if err := Load().Validate(); err != nil {
		t.Errorf("defaults do not validate: %v", err)
	}
}

func TestFreeLimitsComeFromTheEnvironment(t *testing.T) {
	clearFreeLimitsEnv(t)
	t.Setenv("FREELIMITS_FREE_EGRESS_BPS", "2500000")
	t.Setenv("FREELIMITS_FREE_DENY_WEBSOCKET", "true")
	t.Setenv("FREELIMITS_STANDARD_EGRESS_BPS", "50000000")
	got := Load().FreeLimits
	if got.Free != (PlanLimits{EgressBitsPerSecond: 2_500_000, DenyWebSocket: true}) {
		t.Errorf("free %+v", got.Free)
	}
	if got.Standard.EgressBitsPerSecond != 50_000_000 {
		t.Errorf("standard %+v", got.Standard)
	}
}

func TestAMistypedLimitStopsTheBoot(t *testing.T) {
	clearFreeLimitsEnv(t)
	cases := map[string]string{
		"FREELIMITS_FREE_EGRESS_BPS":      "fast",
		"FREELIMITS_STANDARD_EGRESS_BPS":  "-1",
		"FREELIMITS_FREE_DENY_WEBSOCKET":  "maybe",
		"FREELIMITS_STANDARD_EGRESS_BPS ": "",
	}
	for key, bad := range cases {
		if bad == "" {
			continue
		}
		t.Run(key, func(t *testing.T) {
			clearFreeLimitsEnv(t)
			t.Setenv(key, bad)
			if Load().Validate() == nil {
				t.Errorf("%s=%q was accepted", key, bad)
			}
		})
	}
}

func TestForPlanFailsClosedToTheFreeLimits(t *testing.T) {
	cfg := FreeLimitsConfig{
		Free:     PlanLimits{EgressBitsPerSecond: 1_000_000, DenyWebSocket: true},
		Standard: PlanLimits{EgressBitsPerSecond: 9_000_000},
	}
	cases := []struct {
		tier domain.TierType
		want PlanLimits
	}{
		{domain.Free, cfg.Free},
		{domain.Standard, cfg.Standard},
		{domain.Enterprise, PlanLimits{}},
		{domain.TierType("PLATINUM"), cfg.Free},
		{domain.TierType(""), cfg.Free},
	}
	for _, tc := range cases {
		if got := cfg.For(tc.tier); got != tc.want {
			t.Errorf("%q: %+v, want %+v", tc.tier, got, tc.want)
		}
	}
}

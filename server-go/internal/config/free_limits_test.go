package config

import (
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func clearFreeLimitsEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CORS_ORIGINS", "https://app.test")
	for _, plan := range []string{"FREE", "STANDARD"} {
		t.Setenv("FREELIMITS_"+plan+"_EGRESS_BPS", "")
		t.Setenv("FREELIMITS_"+plan+"_DENY_WEBSOCKET", "")
		t.Setenv("FREELIMITS_"+plan+"_MONTHLY_EGRESS_BYTES", "")
		t.Setenv("FREELIMITS_"+plan+"_OVER_CAP_EGRESS_BPS", "")
	}
	t.Setenv("FREELIMITS_CAP_CHECK_SECONDS", "")
	t.Setenv("FREELIMITS_FREE_MAX_DOMAINS_PER_APP", "")
	t.Setenv("FREELIMITS_STANDARD_MAX_DOMAINS_PER_APP", "")
	t.Setenv("FREELIMITS_CAP_MAIL_MAX_ATTEMPTS", "")
	t.Setenv("FREELIMITS_CAP_MAIL_BACKOFF_SECONDS", "")
}

func TestFreeLimitsDefaults(t *testing.T) {
	clearFreeLimitsEnv(t)
	got := Load().FreeLimits
	if got.Free.EgressBitsPerSecond != 10_000_000 || got.Free.DenyWebSocket {
		t.Errorf("free %+v: about 10 Mbit/s, WebSockets allowed", got.Free)
	}
	if got.Standard != (PlanLimits{}) {
		t.Errorf("standard %+v: a paid plan has no cap", got.Standard)
	}
	if err := Load().Validate(); err != nil {
		t.Errorf("defaults do not validate: %v", err)
	}
}

// EXC-1098: Free apps get two custom domains (owner, 21 Dec); a paid plan keeps the fixed per-app cap.
func TestFreeAppsGetTwoCustomDomains(t *testing.T) {
	clearFreeLimitsEnv(t)
	got := Load().FreeLimits
	if got.For("FREE").MaxDomainsPerApp != 2 || got.For("STANDARD").MaxDomainsPerApp != 0 || got.For("ENTERPRISE").MaxDomainsPerApp != 0 {
		t.Errorf("free %+v standard %+v", got.Free, got.Standard)
	}
	t.Setenv("FREELIMITS_FREE_MAX_DOMAINS_PER_APP", "3")
	if Load().FreeLimits.Free.MaxDomainsPerApp != 3 {
		t.Error("the setting does not change Free's number")
	}
	t.Setenv("FREELIMITS_FREE_MAX_DOMAINS_PER_APP", "many")
	if Load().Validate() == nil {
		t.Error("a mistyped number must stop the boot")
	}
}

func TestPlatformHostsListsEveryOwnHost(t *testing.T) {
	cfg := AppConfig{AppDomain: "Apps.Platform.test", DBEndpointDomain: "db.platform.test", AdminHost: "admin.platform.test",
		PublicBaseURL: "https://api.platform.test/v1", StudioURL: "https://studio.platform.test", Sites: SitesConfig{BaseDomain: "sites.platform.test"}}
	want := []string{"apps.platform.test", "db.platform.test", "admin.platform.test", "sites.platform.test", "api.platform.test", "studio.platform.test"}
	got := cfg.PlatformHosts()
	if len(got) != len(want) {
		t.Fatalf("PlatformHosts = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("PlatformHosts[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if hosts := (AppConfig{}).PlatformHosts(); len(hosts) != 0 {
		t.Errorf("an empty config lists %v", hosts)
	}
}

func TestFreeLimitsComeFromTheEnvironment(t *testing.T) {
	clearFreeLimitsEnv(t)
	t.Setenv("FREELIMITS_FREE_EGRESS_BPS", "2500000")
	t.Setenv("FREELIMITS_FREE_DENY_WEBSOCKET", "true")
	t.Setenv("FREELIMITS_STANDARD_EGRESS_BPS", "50000000")
	got := Load().FreeLimits
	if got.Free != (PlanLimits{EgressBitsPerSecond: 2_500_000, DenyWebSocket: true, MaxDomainsPerApp: 2}) {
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

func TestMonthlyEgressCapDefaults(t *testing.T) {
	clearFreeLimitsEnv(t)
	got := Load().FreeLimits
	if got.FreeCap != (EgressCap{MonthlyBytes: 20_000_000_000, ThrottleBitsPerSecond: 64_000}) {
		t.Errorf("free cap %+v: 20 GB a month, then about 64 kbit/s", got.FreeCap)
	}
	if got.StandardCap != (EgressCap{}) {
		t.Errorf("standard cap %+v: a paid plan has no monthly cap", got.StandardCap)
	}
	if got.CapCheckEvery != 5*time.Minute {
		t.Errorf("check every %v", got.CapCheckEvery)
	}
	if got.CapMailMaxAttempts != 5 || got.CapMailBackoff != 10*time.Minute {
		t.Errorf("mail retry %d / %v", got.CapMailMaxAttempts, got.CapMailBackoff)
	}
}

func TestMonthlyEgressCapComesFromTheEnvironment(t *testing.T) {
	clearFreeLimitsEnv(t)
	t.Setenv("FREELIMITS_FREE_MONTHLY_EGRESS_BYTES", "5000000000")
	t.Setenv("FREELIMITS_FREE_OVER_CAP_EGRESS_BPS", "8000")
	t.Setenv("FREELIMITS_STANDARD_MONTHLY_EGRESS_BYTES", "900000000000")
	t.Setenv("FREELIMITS_STANDARD_OVER_CAP_EGRESS_BPS", "1000000")
	t.Setenv("FREELIMITS_CAP_CHECK_SECONDS", "60")
	t.Setenv("FREELIMITS_CAP_MAIL_MAX_ATTEMPTS", "3")
	t.Setenv("FREELIMITS_CAP_MAIL_BACKOFF_SECONDS", "30")
	got := Load().FreeLimits
	if got.FreeCap != (EgressCap{MonthlyBytes: 5_000_000_000, ThrottleBitsPerSecond: 8_000}) {
		t.Errorf("free cap %+v", got.FreeCap)
	}
	if got.StandardCap != (EgressCap{MonthlyBytes: 900_000_000_000, ThrottleBitsPerSecond: 1_000_000}) {
		t.Errorf("standard cap %+v", got.StandardCap)
	}
	if got.CapCheckEvery != time.Minute || got.CapMailMaxAttempts != 3 || got.CapMailBackoff != 30*time.Second {
		t.Errorf("check every %v, mail %d / %v", got.CapCheckEvery, got.CapMailMaxAttempts, got.CapMailBackoff)
	}
}

func TestCapForAPlan(t *testing.T) {
	cfg := FreeLimitsConfig{FreeCap: EgressCap{MonthlyBytes: 1}, StandardCap: EgressCap{MonthlyBytes: 2}}
	if cfg.CapFor(domain.Free).MonthlyBytes != 1 || cfg.CapFor(domain.Standard).MonthlyBytes != 2 {
		t.Error("free and standard read their own cap")
	}
	if cfg.CapFor(domain.Enterprise) != (EgressCap{}) {
		t.Error("enterprise has no cap")
	}
	if cfg.CapFor("MYSTERY").MonthlyBytes != 1 {
		t.Error("an unknown plan gets the Free cap, never none")
	}
}

func TestAMistypedMonthlyCapStopsTheBoot(t *testing.T) {
	for key, bad := range map[string]string{
		"FREELIMITS_FREE_MONTHLY_EGRESS_BYTES":     "lots",
		"FREELIMITS_STANDARD_OVER_CAP_EGRESS_BPS":  "-5",
		"FREELIMITS_CAP_CHECK_SECONDS":             "0",
		"FREELIMITS_CAP_MAIL_MAX_ATTEMPTS":         "often",
		"FREELIMITS_CAP_MAIL_BACKOFF_SECONDS":      "-3",
		"FREELIMITS_FREE_OVER_CAP_EGRESS_BPS":      "slow",
		"FREELIMITS_STANDARD_MONTHLY_EGRESS_BYTES": "-1",
	} {
		t.Run(key, func(t *testing.T) {
			clearFreeLimitsEnv(t)
			t.Setenv(key, bad)
			if err := Load().Validate(); err == nil || !strings.Contains(err.Error(), key) {
				t.Errorf("a bad %s must stop the boot and name the key, got %v", key, err)
			}
		})
	}
}

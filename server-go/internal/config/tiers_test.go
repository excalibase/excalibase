package config

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestGetTierConfig(t *testing.T) {
	tests := []struct {
		tier      domain.TierType
		instances int
		storage   string
		memory    string
		cpu       string
	}{
		{domain.Free, 1, "5Gi", "512Mi", "0.5"},
		// Paid tiers: one instance per node, odd counts (owner decision 2026-09-28).
		{domain.Standard, 3, "50Gi", "4Gi", "2"},
		{domain.Enterprise, 5, "500Gi", "16Gi", "4"},
	}

	for _, tt := range tests {
		tc, err := GetTierConfig(tt.tier)
		if err != nil {
			t.Fatalf("GetTierConfig(%s): %v", tt.tier, err)
		}
		if tc.Instances != tt.instances {
			t.Errorf("%s instances: got %d, want %d", tt.tier, tc.Instances, tt.instances)
		}
		if tc.StorageSize != tt.storage {
			t.Errorf("%s storage: got %s, want %s", tt.tier, tc.StorageSize, tt.storage)
		}
		if tc.Memory != tt.memory {
			t.Errorf("%s memory: got %s, want %s", tt.tier, tc.Memory, tt.memory)
		}
		if tc.CPU != tt.cpu {
			t.Errorf("%s cpu: got %s, want %s", tt.tier, tc.CPU, tt.cpu)
		}
	}
}

func TestGetTierConfigUnknown(t *testing.T) {
	_, err := GetTierConfig("UNKNOWN")
	if err == nil {
		t.Error("expected error for unknown tier")
	}
}

func TestGetTierConfig_AutoPauseDefaults(t *testing.T) {
	cases := map[domain.TierType]int{domain.Free: 7, domain.Standard: 0, domain.Enterprise: 0}
	for tier, want := range cases {
		tc, err := GetTierConfig(tier)
		if err != nil {
			t.Fatalf("GetTierConfig(%s): %v", tier, err)
		}
		if tc.AutoPauseAfterDays != want {
			t.Errorf("%s autoPauseAfterDays: got %d, want %d", tier, tc.AutoPauseAfterDays, want)
		}
	}
}

func TestEveryBuiltInTierIsBackedUp(t *testing.T) {
	for _, tier := range []domain.TierType{domain.Free, domain.Standard, domain.Enterprise} {
		tc, err := GetTierConfig(tier)
		if err != nil {
			t.Fatalf("GetTierConfig(%s): %v", tier, err)
		}
		if !tc.BackupEnabled {
			t.Errorf("%s has no backups", tier)
		}
	}
}

// Owner decision 2026-09-28: each plan has a disk it starts with and a disk it
// may grow to. Free is fixed.
func TestTiersHaveAStartingAndAMaximumDisk(t *testing.T) {
	want := map[domain.TierType][2]string{
		domain.Free:       {"5Gi", "5Gi"},
		domain.Standard:   {"50Gi", "500Gi"},
		domain.Enterprise: {"500Gi", "2Ti"},
	}
	for tier, sizes := range want {
		tc, err := GetTierConfig(tier)
		if err != nil {
			t.Fatalf("%s: %v", tier, err)
		}
		if tc.StorageSize != sizes[0] || tc.MaxStorageSize != sizes[1] {
			t.Errorf("%s: start %q max %q, want %q %q", tier, tc.StorageSize, tc.MaxStorageSize, sizes[0], sizes[1])
		}
	}
}

// EXC-523 defaults, editable by a platform admin with the rest of the plan.
func TestTiersCapAnAppsDisk(t *testing.T) {
	want := map[domain.TierType]string{domain.Free: "1Gi", domain.Standard: "20Gi", domain.Enterprise: "100Gi"}
	for tier, size := range want {
		tc, err := GetTierConfig(tier)
		if err != nil {
			t.Fatalf("%s: %v", tier, err)
		}
		if tc.MaxAppDiskSize != size {
			t.Errorf("%s: app disk cap %q, want %q", tier, tc.MaxAppDiskSize, size)
		}
	}
}

// Owner decision 2026-09-29 (EXC-524): apps per project by plan, editable by a platform admin.
func TestTiersCapAppsPerProject(t *testing.T) {
	want := map[domain.TierType]int{domain.Free: 2, domain.Standard: 5, domain.Enterprise: 20}
	for tier, limit := range want {
		tc, err := GetTierConfig(tier)
		if err != nil {
			t.Fatalf("%s: %v", tier, err)
		}
		if tc.MaxApps != limit {
			t.Errorf("%s: max apps %d, want %d", tier, tc.MaxApps, limit)
		}
	}
}

// Owner 2026-12-02 (EXC-660): live previews of one app's pull requests, Free 1 and Standard 3.
func TestTiersCapAppPreviewsPerProject(t *testing.T) {
	want := map[domain.TierType]int{domain.Free: 1, domain.Standard: 3, domain.Enterprise: 10}
	for tier, limit := range want {
		tc, err := GetTierConfig(tier)
		if err != nil {
			t.Fatalf("%s: %v", tier, err)
		}
		if tc.MaxAppPreviews != limit {
			t.Errorf("%s: max app previews %d, want %d", tier, tc.MaxAppPreviews, limit)
		}
	}
}

// EXC-620: a plan's Sites limits. FREE keeps the numbers Sites shipped with
// (ADR 0043 decision 11); 25 MiB a file is Cloudflare's own ceiling on every plan.
func TestTiersCarryTheirSiteLimits(t *testing.T) {
	const mib = int64(1) << 20
	want := map[domain.TierType]SiteTierLimits{
		domain.Free: {MaxSites: 5, MaxDeployBytes: 100 * mib, MaxFiles: 20_000, MaxFileBytes: 25 * mib, MaxDeploysPerHour: 30, MaxCustomDomains: 2, MaxPreviews: 2,
			MaxServerSites: 1, MaxServerBundleBytes: 10 * mib, MaxServerCPUMillis: 50, MaxServerSubrequests: 20},
		domain.Standard: {MaxSites: 20, MaxDeployBytes: 100 * mib, MaxFiles: 20_000, MaxFileBytes: 25 * mib, MaxDeploysPerHour: 120, MaxCustomDomains: 5, MaxPreviews: 10,
			MaxServerSites: 3, MaxServerBundleBytes: 30 * mib, MaxServerCPUMillis: 2000, MaxServerSubrequests: 200},
		domain.Enterprise: {MaxSites: 50, MaxDeployBytes: 100 * mib, MaxFiles: 20_000, MaxFileBytes: 25 * mib, MaxDeploysPerHour: 300, MaxCustomDomains: 10, MaxPreviews: 25,
			MaxServerSites: 10, MaxServerBundleBytes: 30 * mib, MaxServerCPUMillis: 2000, MaxServerSubrequests: 200},
	}
	for tier, limits := range want {
		tc, err := GetTierConfig(tier)
		if err != nil {
			t.Fatalf("%s: %v", tier, err)
		}
		if tc.Sites != limits {
			t.Errorf("%s: site limits %+v, want %+v", tier, tc.Sites, limits)
		}
	}
}

// EXC-784: an idle Free database writes a 16 MB segment every five minutes (4.6 GB a day)
// that fills a 5Gi disk in days once uploads fail; Free ships hourly instead. Other plans
// keep the operator's default, so they name none.
func TestBuiltInTiers_OnlyFreeShipsWALHourly(t *testing.T) {
	for tier, want := range map[domain.TierType]string{domain.Free: "1h", domain.Standard: "", domain.Enterprise: ""} {
		tc, err := GetTierConfig(tier)
		if err != nil {
			t.Fatal(err)
		}
		if tc.ArchiveTimeout != want {
			t.Errorf("%s archive timeout = %q, want %q", tier, tc.ArchiveTimeout, want)
		}
	}
}

// Bug 56: 512Mi cannot hold 100 busy sessions, so Free allows 60 and the plans
// that have the memory keep Postgres's 100. The number is the plan's.
func TestEachPlanNamesItsConnectionLimit(t *testing.T) {
	for tier, want := range map[domain.TierType]int{domain.Free: 60, domain.Standard: 100, domain.Enterprise: 100} {
		plan, err := GetTierConfig(tier)
		if err != nil {
			t.Fatalf("GetTierConfig(%s): %v", tier, err)
		}
		if got := plan.ConnectionLimit(); got != want {
			t.Errorf("%s allows %d connections, want %d", tier, got, want)
		}
	}
}

// A plan that names none (a stored row, a test plan) is Postgres's own 100.
func TestAPlanWithoutALimitKeepsPostgresDefault(t *testing.T) {
	if got := (TierConfig{}).ConnectionLimit(); got != 100 || DefaultMaxConnections != 100 {
		t.Errorf("limit of an unnamed plan = %d, want 100", got)
	}
}

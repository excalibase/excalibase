package config

import "testing"

// EXC-658: drains need the forwarder's token; a single host's read the lines hostlogs stores, so there they need
// hostlogs too; Kubernetes reads the chart's Loki.
func TestLogDrainsAvailable_OnASingleHostNeedHostLogs(t *testing.T) {
	cases := []struct {
		mode  string
		loki  string
		token string
		want  bool
	}{
		{"docker", "", "t", false},
		{"docker", "http://loki:3100", "t", true},
		{"docker", "http://loki:3100", "", false},
		{"kubernetes", "", "t", true},
		{"kubernetes", "", "", false},
		{"", "", "t", true},
	}
	for _, tc := range cases {
		cfg := AppConfig{ProvisionerMode: tc.mode, LogForwarderToken: tc.token, HostLogs: HostLogs{LokiURL: tc.loki}}
		if got := cfg.LogDrainsAvailable(); got != tc.want {
			t.Errorf("mode %q, loki %q, token %q: log drains available = %v, want %v", tc.mode, tc.loki, tc.token, got, tc.want)
		}
	}
}

// Host monitoring is a single host's, the crash-loop guard and the maintenance updates are Kubernetes's: each
// reads a source only its platform has (EXC-670, EXC-839, EXC-751). The guard also needs app hosting.
func TestPlatformCapabilities(t *testing.T) {
	cases := []struct {
		mode                        string
		hosting                     bool
		metrics, guard, maintenance bool
	}{
		{"docker", true, true, false, false},
		{"docker", false, true, false, false},
		{"kubernetes", true, false, true, true},
		{"kubernetes", false, false, false, true},
		{"", true, false, true, true},
	}
	for _, tc := range cases {
		cfg := AppConfig{ProvisionerMode: tc.mode, AppHostingEnabled: tc.hosting}
		if cfg.HostMetricsAvailable() != tc.metrics || cfg.CrashLoopGuardAvailable() != tc.guard || cfg.MaintenanceUpdatesAvailable() != tc.maintenance {
			t.Errorf("mode %q hosting %v: metrics %v guard %v maintenance %v", tc.mode, tc.hosting,
				cfg.HostMetricsAvailable(), cfg.CrashLoopGuardAvailable(), cfg.MaintenanceUpdatesAvailable())
		}
	}
}

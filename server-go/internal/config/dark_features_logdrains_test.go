package config

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-658: a single host's drains read the lines hostlogs stores, so there
// the flag needs hostlogs; Kubernetes reads the chart's Loki and keeps it.
func TestDarkFeatures_LogDrainsOnASingleHostNeedHostLogs(t *testing.T) {
	cases := []struct {
		mode string
		loki string
		on   []features.Feature
		want bool
	}{
		{"docker", "", []features.Feature{features.LogDrains}, false},
		{"docker", "http://loki:3100", []features.Feature{features.LogDrains}, true},
		{"kubernetes", "", []features.Feature{features.LogDrains}, true},
		{"", "", []features.Feature{features.LogDrains}, true},
		{"docker", "http://loki:3100", []features.Feature{}, false},
	}
	for _, tc := range cases {
		cfg := AppConfig{AppTmpPercent: 25, ProvisionerMode: tc.mode, DarkFeatures: tc.on, HostLogs: HostLogs{LokiURL: tc.loki}}
		if got := cfg.Features().Enabled(context.Background(), features.LogDrains); got != tc.want {
			t.Errorf("mode %q, loki %q with %v: logdrains=%v, want %v", tc.mode, tc.loki, tc.on, got, tc.want)
		}
	}
}

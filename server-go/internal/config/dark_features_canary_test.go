package config

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-919: a canary is a blue-green deploy that stops half way, so it needs blue-green on. Its extra copies are
// not billed yet, so an install that burns credit gets no canary rather than free compute. A single host runs
// none until its runtime routes a share.
func TestDarkFeatures_CanaryNeedsBlueGreenAndNoCreditBurn(t *testing.T) {
	cases := []struct {
		mode string
		on   []features.Feature
		want bool
	}{
		{"kubernetes", []features.Feature{features.AppCanary, features.AppBlueGreen}, true},
		{"kubernetes", []features.Feature{features.AppCanary}, false},
		{"kubernetes", []features.Feature{features.AppCanary, features.AppBlueGreen, features.CreditBurn}, false},
		{"docker", []features.Feature{features.AppCanary, features.AppBlueGreen}, false},
	}
	for _, tc := range cases {
		got := AppConfig{AppTmpPercent: 25, ProvisionerMode: tc.mode, DarkFeatures: tc.on}.Features().Enabled(context.Background(), features.AppCanary)
		if got != tc.want {
			t.Errorf("mode %q with %v: canary=%v, want %v", tc.mode, tc.on, got, tc.want)
		}
	}
}

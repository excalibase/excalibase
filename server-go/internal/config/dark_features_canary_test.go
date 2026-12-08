package config

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-919: a canary is a blue-green deploy that stops half way, so it needs blue-green on. Its extra copies are
// billed as a surge, so an install that burns credit without surge billing gets no canary rather than free compute. A single host routes
// a share too.
func TestDarkFeatures_CanaryNeedsBlueGreenAndItsCopiesBilled(t *testing.T) {
	cases := []struct {
		mode string
		on   []features.Feature
		want bool
	}{
		{"kubernetes", []features.Feature{features.AppCanary, features.AppBlueGreen}, true},
		{"kubernetes", []features.Feature{features.AppCanary}, false},
		{"kubernetes", []features.Feature{features.AppCanary, features.AppBlueGreen, features.CreditBurn}, false},
		{"kubernetes", []features.Feature{features.AppCanary, features.AppBlueGreen, features.CreditBurn, features.AppSurgeBilling}, true},
		{"docker", []features.Feature{features.AppCanary, features.AppBlueGreen}, true},
	}
	for _, tc := range cases {
		got := AppConfig{AppTmpPercent: 25, ProvisionerMode: tc.mode, DarkFeatures: tc.on}.Features().Enabled(context.Background(), features.AppCanary)
		if got != tc.want {
			t.Errorf("mode %q with %v: canary=%v, want %v", tc.mode, tc.on, got, tc.want)
		}
	}
}

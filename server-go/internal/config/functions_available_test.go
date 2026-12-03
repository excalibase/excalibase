package config

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

func TestFunctionsAvailable(t *testing.T) {
	cases := []struct {
		name string
		cfg  AppConfig
		want bool
	}{
		{"kubernetes runs a runtime per project", AppConfig{ProvisionerMode: "kubernetes"}, true},
		{"unset mode is not a single host", AppConfig{}, true},
		{"single host without a runtime", AppConfig{ProvisionerMode: "docker"}, false},
		{"single host with a runtime named", AppConfig{ProvisionerMode: "docker", DenoRuntimeURLEnv: "http://deno-runtime:8000"}, true},
		{"single host with the per-project runtime flag on", AppConfig{ProvisionerMode: "docker", DarkFeatures: []features.Feature{features.FunctionRuntimeDocker}}, true},
		{"single host with another flag on", AppConfig{ProvisionerMode: "docker", DarkFeatures: []features.Feature{features.S3}}, false},
	}
	for _, tc := range cases {
		if got := tc.cfg.FunctionsAvailable(); got != tc.want {
			t.Errorf("%s: FunctionsAvailable = %v, want %v", tc.name, got, tc.want)
		}
	}
}

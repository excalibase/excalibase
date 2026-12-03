package config

import "testing"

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
	}
	for _, tc := range cases {
		if got := tc.cfg.FunctionsAvailable(); got != tc.want {
			t.Errorf("%s: FunctionsAvailable = %v, want %v", tc.name, got, tc.want)
		}
	}
}

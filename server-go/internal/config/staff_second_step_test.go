package config

import "testing"

func TestStaffSecondStepIsAlwaysRequiredOnCloud(t *testing.T) {
	for _, raw := range []string{"", "false", "0", "true"} {
		t.Setenv(staffSecondStepEnv, raw)
		if !(AppConfig{DeploymentMode: modeCloud}).StaffSecondStepRequired() {
			t.Fatalf("cloud with %s=%q must require it", staffSecondStepEnv, raw)
		}
	}
}

func TestStaffSecondStepOnSelfHostIsOptIn(t *testing.T) {
	cases := map[string]bool{"": false, "false": false, "FALSE": false, "0": false, "true": true, "1": true, "off": true, "maybe": true}
	for raw, want := range cases {
		t.Setenv(staffSecondStepEnv, raw)
		if got := (AppConfig{DeploymentMode: "selfhosted"}).StaffSecondStepRequired(); got != want {
			t.Fatalf("self-host with %q: got %v, want %v", raw, got, want)
		}
	}
}

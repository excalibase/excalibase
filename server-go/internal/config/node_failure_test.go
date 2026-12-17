package config

import "testing"

func TestLoadNodeFailureTolerationSeconds(t *testing.T) {
	cases := map[string]int{"": 30, "45": 45, "0": 0}
	for raw, want := range cases {
		t.Setenv("NODE_FAILURE_TOLERATION_SECONDS", raw)
		if got := Load().NodeFailureTolerationSeconds; got != want {
			t.Errorf("NODE_FAILURE_TOLERATION_SECONDS=%q gave %d, want %d", raw, got, want)
		}
	}
}

func TestValidateNodeFailureTolerationSecondsRefusesJunk(t *testing.T) {
	for _, raw := range []string{"-1", "soon", "1.5"} {
		t.Setenv("NODE_FAILURE_TOLERATION_SECONDS", raw)
		cfg := Load()
		if err := cfg.validateNodeFailureTolerationSeconds(); err == nil {
			t.Errorf("%q passed validation", raw)
		}
	}
	for _, seconds := range []int{0, 1, 30, 300} {
		if err := (AppConfig{NodeFailureTolerationSeconds: seconds}).validateNodeFailureTolerationSeconds(); err != nil {
			t.Errorf("%d refused: %v", seconds, err)
		}
	}
}

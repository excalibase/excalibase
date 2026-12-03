package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// The cutover is one switch: with it on the due-work dispatcher runs the work
// and the old sweeps stay off, with it off the old sweeps run as they did.
func TestTheCutoverSwitchesTheLegacySweepsOffAndTheDispatcherOn(t *testing.T) {
	cases := []struct {
		name                          string
		cfg                           config.AppConfig
		legacyFunctions, legacyBackup bool
	}{
		{"off", config.AppConfig{SchedulerEnabled: true}, true, true},
		{"on", config.AppConfig{SchedulerEnabled: true, DueWorkEnabled: true}, false, false},
		{"scheduler disabled", config.AppConfig{}, false, true},
	}
	for _, c := range cases {
		if got := legacyFunctionSweepRuns(c.cfg); got != c.legacyFunctions {
			t.Errorf("%s: legacy function sweep runs = %v, want %v", c.name, got, c.legacyFunctions)
		}
		if got := legacyBackupCronRuns(c.cfg); got != c.legacyBackup {
			t.Errorf("%s: legacy backup cron runs = %v, want %v", c.name, got, c.legacyBackup)
		}
	}
}

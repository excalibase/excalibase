package config

import (
	"testing"
	"time"
)

// EXC-946: a single-host journey cannot wait a quarter of an hour for each
// deletion, so an operator may shorten the sweep; the default stays 15 minutes.
func TestDeletionSweepIntervalDefaultsToFifteenMinutes(t *testing.T) {
	if got := DeletionSweepInterval(15 * time.Minute); got != 15*time.Minute {
		t.Errorf("got %v", got)
	}
}

func TestDeletionSweepIntervalReadsSeconds(t *testing.T) {
	t.Setenv("EXCALIBASE_DELETION_SWEEP_INTERVAL_SECONDS", "20")
	if got := DeletionSweepInterval(15 * time.Minute); got != 20*time.Second {
		t.Errorf("got %v", got)
	}
}

func TestDeletionSweepIntervalRefusesAHammeringValue(t *testing.T) {
	for _, raw := range []string{"1", "0", "-5", "soon"} {
		if _, err := parseDeletionSweepSeconds(raw, 15*time.Minute); err == nil {
			t.Errorf("%q was accepted", raw)
		}
	}
}

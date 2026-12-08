package main

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// EXC-946: the sweep runs every 15 minutes unless the operator shortens it,
// and the journeys' deletions follow the shorter sweep.
func TestDeletionSweeperIntervalFollowsTheOperator(t *testing.T) {
	if got := deletionSweepEvery(); got != service.DefaultDeletionSweepInterval {
		t.Errorf("default = %v", got)
	}
	t.Setenv("EXCALIBASE_DELETION_SWEEP_INTERVAL_SECONDS", "30")
	if got := deletionSweepEvery(); got != 30*time.Second {
		t.Errorf("set = %v", got)
	}
}

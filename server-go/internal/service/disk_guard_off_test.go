package service

import (
	"testing"
)

// Switched off, the guard lifts every hold it finds and does nothing else.
func TestAGuardSwitchedOffOnlyLiftsHolds(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(2)
	lab.wantHeld(true)

	lab.guard.SwitchOff()
	lab.clock = lab.clock.Add(guardIdle)
	lab.looks(1)
	lab.wantHeld(false)

	lab.clock = lab.clock.Add(guardIdle)
	lab.looks(2)
	lab.wantHeld(false)
}

// A database that was never held is not read, held or written to.
func TestAGuardSwitchedOffLeavesAFullDiskAlone(t *testing.T) {
	lab := newGuardLab(t)
	lab.guard.SwitchOff()
	lab.disk.availableKiB = kib(0.1)
	lab.looks(3)
	lab.wantHeld(false)
	if len(lab.mock.ExecStdin) != 0 {
		t.Fatalf("it was touched: %v", lab.mock.ExecStdin)
	}
}

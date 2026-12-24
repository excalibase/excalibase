package service

import (
	"context"
	"errors"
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

// Nobody watches the disks any more, so the alerts the guard raised for staff close.
func TestAGuardSwitchedOffClosesItsStaffAlerts(t *testing.T) {
	lab := newGuardLab(t)
	inst, err := lab.svc.store.FindByProjectID(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	metrics := []string{staffDownMetric, staffNoRescueMetric, staffNotGrownMetric}
	for _, metric := range metrics {
		lab.guard.staffAlert(context.Background(), metric, inst, true, "Project %s")
		if lab.platformAlerts(metric) != 1 {
			t.Fatalf("%s was not raised", metric)
		}
	}
	lab.guard.SwitchOff()
	lab.looks(1)
	for _, metric := range metrics {
		if lab.platformAlerts(metric) != 0 {
			t.Errorf("%s stayed open", metric)
		}
	}
}

// A hold that could not be lifted yet tells its owners nothing new: no "now read-only" mail while off.
func TestAGuardSwitchedOffSaysNothingUntilTheHoldIsLifted(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(2)
	lab.wantHeld(true)
	told := len(lab.notices.told)

	lab.guard.SwitchOff()
	lab.mock.UpdateCRDError = errors.New("the cluster cannot be written")
	lab.clock = lab.clock.Add(guardIdle)
	if err := lab.look(); err == nil {
		t.Fatal("the failed lift was not reported")
	}
	if len(lab.notices.told) != told {
		t.Fatalf("told while still held: %+v", lab.notices.told[told:])
	}
	lab.mock.UpdateCRDError = nil
	lab.clock = lab.clock.Add(guardIdle)
	lab.looks(1)
	lab.wantHeld(false)
	if got := lab.notices.last(); got != (heldNotice{}) {
		t.Fatalf("told %+v", got)
	}
}

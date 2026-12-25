package service

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A database whose volume has room (EXC-1260): a 2Gi plan disk on a 5Gi volume.
func newRoomLab(t *testing.T) *guardLab {
	t.Helper()
	lab := newGuardLab(t)
	giveRoom(t, lab.mock)
	lab.disk.sizeKiB, lab.disk.availableKiB, lab.disk.dataKiB = kib(4.9), kib(3), kib(0.5)
	return lab
}

func TestDataOverThePlanDiskHoldsADatabaseWithRoom(t *testing.T) {
	lab := newRoomLab(t)
	lab.disk.dataKiB = kib(2.05)
	lab.looks(1)
	lab.wantHeld(false)
	lab.looks(1)
	lab.wantHeld(true)
	if state, _ := lab.held(); state.Uploads {
		t.Error("the customer's own data was blamed on backup uploads")
	}
	if lab.notices.last().rescued {
		t.Error("a database with room was given the extra gigabyte")
	}
}

func TestDataUnderThePlanDiskWithSafetyRoomIsLeftAlone(t *testing.T) {
	lab := newRoomLab(t)
	lab.disk.dataKiB, lab.disk.availableKiB = kib(1.9), kib(1.1)
	lab.looks(3)
	lab.wantHeld(false)
}

func TestADatabaseWithRoomIsHeldWhileOneGibibyteIsStillFree(t *testing.T) {
	lab := newRoomLab(t)
	lab.disk.availableKiB, lab.disk.waiting = kib(0.95), 40
	lab.looks(2)
	lab.wantHeld(true)
	if state, _ := lab.held(); !state.Uploads {
		t.Error("a volume filled by files waiting for upload is ours")
	}
}

func TestAPaidDatabaseWithRoomIsHeldToo(t *testing.T) {
	lab := newRoomLab(t)
	lab.moveTo(domain.Standard)
	lab.disk.dataKiB = kib(2.5)
	lab.looks(2)
	lab.wantHeld(true)
}

func TestADatabaseWithRoomTakesWritesAgainOnceItsDataFits(t *testing.T) {
	lab := newRoomLab(t)
	lab.disk.dataKiB = kib(2.05)
	lab.looks(3)
	lab.clock = lab.clock.Add(11 * time.Minute)
	lab.disk.dataKiB = kib(1.9)
	lab.looks(3)
	lab.wantHeld(true) // less than 5 % under the plan disk: it would flap
	lab.disk.dataKiB = kib(1.5)
	lab.looks(3)
	lab.wantHeld(false)
}

func TestLogsFillingADatabaseUnderItsPlanSizeAreOursAndStaffHearFirst(t *testing.T) {
	lab := newRoomLab(t)
	lab.disk.dataKiB, lab.disk.availableKiB = kib(1), kib(1.4) // no file waits for upload
	lab.looks(2)
	lab.wantHeld(false)
	if lab.platformAlerts(staffLogsMetric) != 1 {
		t.Fatal("staff were not told before the hold")
	}
	lab.disk.availableKiB = kib(0.9)
	lab.looks(2)
	lab.wantHeld(true)
	if state, _ := lab.held(); !state.Uploads {
		t.Error("the platform's files were blamed on the customer")
	}
}

// The wait for 256 MiB under the plan is for a hold the customer's data caused. A hold our logs caused
// ends when the logs are gone, however close to the plan's size the data is.
func TestAHoldOurLogsCausedEndsWhenTheRoomReturns(t *testing.T) {
	lab := newRoomLab(t)
	lab.disk.dataKiB, lab.disk.availableKiB = kib(1.95), kib(0.9)
	lab.looks(2)
	lab.wantHeld(true)
	lab.clock = lab.clock.Add(11 * time.Minute)
	lab.disk.availableKiB = kib(2.5)
	lab.looks(3)
	lab.wantHeld(false)
}

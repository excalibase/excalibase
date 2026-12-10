package sshtunnel

import "testing"

// takes reports whether the gate gave the user a slot.
func takes(gate *FairGate, userID string) bool {
	_, ok := gate.Acquire(userID)
	return ok
}

func TestFairGate_OneUserAtItsCapDoesNotBlockAnother(t *testing.T) {
	gate := NewFairGate(2, 10)
	for i := range 2 {
		if !takes(gate, userX) {
			t.Fatalf("slot %d refused", i)
		}
	}
	if takes(gate, userX) {
		t.Fatal("a third slot for one user")
	}
	if !takes(gate, userY) {
		t.Fatal("another user was refused")
	}
}

func TestFairGate_TheTotalCapHolds(t *testing.T) {
	gate := NewFairGate(5, 2)
	gate.Acquire(userX)
	gate.Acquire(userY)
	if takes(gate, "user-z") {
		t.Fatal("past the total cap")
	}
}

func TestFairGate_ReleaseGivesTheSlotBackOnce(t *testing.T) {
	gate := NewFairGate(1, 1)
	release, ok := gate.Acquire(userX)
	if !ok {
		t.Fatal("first slot refused")
	}
	release()
	release()
	if !takes(gate, userY) {
		t.Fatal("the slot was not given back")
	}
	if takes(gate, userX) {
		t.Fatal("a double release freed a second slot")
	}
}

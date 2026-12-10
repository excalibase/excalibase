package sshtunnel

import "testing"

func TestFairGate_OneUserAtItsCapDoesNotBlockAnother(t *testing.T) {
	gate := NewFairGate(2, 10)
	for i := range 2 {
		if _, ok := gate.Acquire(userX); !ok {
			t.Fatalf("slot %d refused", i)
		}
	}
	if _, ok := gate.Acquire(userX); ok {
		t.Fatal("a third slot for one user")
	}
	if _, ok := gate.Acquire(userY); !ok {
		t.Fatal("another user was refused")
	}
}

func TestFairGate_TheTotalCapHolds(t *testing.T) {
	gate := NewFairGate(5, 2)
	gate.Acquire(userX)
	gate.Acquire(userY)
	if _, ok := gate.Acquire("user-z"); ok {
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
	if _, ok := gate.Acquire(userY); !ok {
		t.Fatal("the slot was not given back")
	}
	if _, ok := gate.Acquire(userX); ok {
		t.Fatal("a double release freed a second slot")
	}
}

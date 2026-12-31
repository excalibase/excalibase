package domain

import "testing"

// A project somebody is working on is asked again later; one that is settled or going away is not.
func TestIsBetweenStates(t *testing.T) {
	for status, want := range map[string]bool{
		string(StatusRestoring): true, string(StatusPausing): true, string(StatusResuming): true, StatusProvisioning: true,
		string(StatusUpgrading): true, string(StagePromoting): true,
		string(StatusActive): false, string(StatusPaused): false, string(StatusPendingDeletion): false, "": false,
	} {
		if got := IsBetweenStates(status); got != want {
			t.Errorf("IsBetweenStates(%q) = %v, want %v", status, got, want)
		}
	}
}

package apppreviews

import "testing"

// There is nothing to upgrade to by yourself (EXC-1640).
func TestNoRoomForAPreviewNamesSupport(t *testing.T) {
	if want := "no room in your plan for another running preview; remove a preview or write to support"; FailureNoRoom != want {
		t.Errorf("FailureNoRoom = %q", FailureNoRoom)
	}
}

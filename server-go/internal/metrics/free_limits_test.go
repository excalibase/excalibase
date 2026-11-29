package metrics

import "testing"

func TestTheUnenforcedGaugeFollowsEachReasonSeparately(t *testing.T) {
	SetFreeLimitsUnenforced("reason-a", true)
	if !FreeLimitsUnenforced("reason-a") || FreeLimitsUnenforced("reason-b") {
		t.Fatal("only the reason that was raised may read 1")
	}
	SetFreeLimitsUnenforced("reason-a", false)
	if FreeLimitsUnenforced("reason-a") {
		t.Error("clearing a reason must read 0")
	}
}

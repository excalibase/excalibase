package service

import "testing"

// EXC-1399: switching off a collection that is not on takes nothing away, so it
// closes nobody.
func TestSwitchingOffACollectionThatIsNotOnClosesNobody(t *testing.T) {
	h, docs, events := changeHarness(t)
	before := h.declaredNow(t)
	for range 2 {
		if err := h.switchOff("ghost"); err != nil {
			t.Fatal(err)
		}
	}
	if events.closes() || docs.raised != 0 || h.declaredNow(t) != before {
		t.Fatalf("events %v, version raised %d times, declared %s", events.kinds, docs.raised, h.declaredNow(t))
	}
}

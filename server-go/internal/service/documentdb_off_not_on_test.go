package service

import (
	"strings"
	"testing"
)

// EXC-1399: switching off a collection that is not on takes nothing away, so it
// closes nobody.
func TestSwitchingOffACollectionThatIsNotOnClosesNobody(t *testing.T) {
	h, docs, events := changeHarness(t)
	for range 2 {
		if err := h.switchOff("ghost"); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.declaredNow(t); events.closes() || docs.raised != 0 || !strings.Contains(got, `"orders"`) || !strings.Contains(got, `"items"`) {
		t.Fatalf("events %v, version raised %d times, declared %s", events.kinds, docs.raised, got)
	}
}

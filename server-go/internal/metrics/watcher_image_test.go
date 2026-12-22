package metrics

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestWatcherImageRollsAreCountedByOutcome(t *testing.T) {
	before := testutil.ToFloat64(watcherImageRolls.WithLabelValues(WatcherRollDone))
	WatcherImageRolled(WatcherRollDone)
	if got := testutil.ToFloat64(watcherImageRolls.WithLabelValues(WatcherRollDone)); got != before+1 {
		t.Fatalf("rolled = %v, want %v", got, before+1)
	}
	if got := testutil.ToFloat64(watcherImageRolls.WithLabelValues(WatcherRollFailed)); got != 0 {
		t.Errorf("failed = %v, want untouched", got)
	}
}

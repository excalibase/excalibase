package metrics

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestIAMMirrorDriftCountsByKind(t *testing.T) {
	beforeMissing := testutil.ToFloat64(iamMirrorDrift.WithLabelValues(IAMMirrorMissing))
	beforeStale := testutil.ToFloat64(iamMirrorDrift.WithLabelValues(IAMMirrorStale))
	IAMMirrorDrift(IAMMirrorMissing, 3)
	IAMMirrorDrift(IAMMirrorStale, 2)
	if got := testutil.ToFloat64(iamMirrorDrift.WithLabelValues(IAMMirrorMissing)) - beforeMissing; got != 3 {
		t.Fatalf("missing = %v, want 3", got)
	}
	if got := testutil.ToFloat64(iamMirrorDrift.WithLabelValues(IAMMirrorStale)) - beforeStale; got != 2 {
		t.Fatalf("stale = %v, want 2", got)
	}
}

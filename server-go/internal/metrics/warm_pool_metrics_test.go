package metrics

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestWarmPoolStepsAreCountedByActionAndOutcome(t *testing.T) {
	before := testutil.ToFloat64(warmPoolSteps.WithLabelValues("wake", "failed"))
	WarmPool{}.ObserveWarmPoolStep("wake", false, 300*time.Millisecond)
	WarmPool{}.ObserveWarmPoolStep("wake", true, 300*time.Millisecond)
	if got := testutil.ToFloat64(warmPoolSteps.WithLabelValues("wake", "failed")); got != before+1 {
		t.Fatalf("failed wakes = %v, want %v", got, before+1)
	}
	if got := testutil.CollectAndCount(warmPoolStepSeconds); got == 0 {
		t.Fatal("no step duration recorded")
	}
}

func TestWarmPoolPlanIsExported(t *testing.T) {
	WarmPool{}.SetWarmPoolPlan(3, 5, 1, 2)
	for kind, want := range map[string]float64{"warm": 3, "keep": 5, "cool": 1, "deferred": 2} {
		if got := testutil.ToFloat64(warmPoolPlan.WithLabelValues(kind)); got != want {
			t.Errorf("%s = %v, want %v", kind, got, want)
		}
	}
}

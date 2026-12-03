package metrics

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestFailedRetryCapRefusalsAreCounted(t *testing.T) {
	before := testutil.ToFloat64(failedRetryRefusals)
	FailedRetryCapRefused()
	if got := testutil.ToFloat64(failedRetryRefusals); got != before+1 {
		t.Fatalf("counter %v, want %v", got, before+1)
	}
}

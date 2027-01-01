package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Reasons the credit meter did something an operator should be able to see (EXC-866).
const (
	// CreditMeterUnmeteredPlan: an org on a plan the meter does not charge was not sampled.
	CreditMeterUnmeteredPlan = "unmetered_plan"
	// CreditMeterUnrecordedSize: a database whose size was never recorded was billed at its plan's default size.
	CreditMeterUnrecordedSize = "unrecorded_size"
	// CreditMeterRepricedHour: an hour already on the ledger came out at a different amount on a retry and was kept as billed.
	CreditMeterRepricedHour = "repriced_hour"
	// CreditMeterShortfallHour: the credit could not pay all of an hour.
	CreditMeterShortfallHour = "shortfall_hour"
	// CreditMeterDroppedPostStepSample: the sample after a step was not taken: too many were waiting, the step held its
	// lock too long, or it failed; the next regular sample covers it.
	CreditMeterDroppedPostStepSample = "dropped_post_step_sample"
	// CreditMeterFailedStepSample: the sample inside a step failed and was undone, the step went on; the sample after it covers it.
	CreditMeterFailedStepSample = "failed_step_sample"
	// CreditMeterPauseFailed: pausing a service for used-up credit failed and will be retried after a backoff.
	CreditMeterPauseFailed = "pause_failed"
	// CreditMeterPauseStuck: a service that still fails to pause after waiting the longest backoff was skipped so it cannot block the org.
	CreditMeterPauseStuck = "pause_stuck"
	// CreditMeterSurgeNotRecorded: the warm copies of a blue-green switch could not be written down, so their time is not billed (EXC-918).
	CreditMeterSurgeNotRecorded = "surge_not_recorded"
)

var creditMeterEvents = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "excalibase_credit_meter_events_total",
		Help: "Credit meter cases an operator should see, by reason.",
	},
	[]string{"reason"},
)

// CountCreditMeterEvent records one credit meter case.
func CountCreditMeterEvent(reason string) {
	creditMeterEvents.WithLabelValues(reason).Inc()
}

// CreditMeterEvents is the counter behind one reason, for tests and dashboards that read it back.
func CreditMeterEvents(reason string) prometheus.Counter {
	return creditMeterEvents.WithLabelValues(reason)
}

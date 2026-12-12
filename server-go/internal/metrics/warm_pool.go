package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// warmPoolSteps counts the serverless warm pool's sleeps, wakes, warms and
	// cools by outcome (EXC-994). No project label: cardinality stays fixed.
	warmPoolSteps = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "excalibase_warm_pool_steps_total",
			Help: "Serverless warm pool actions, by action and outcome.",
		},
		[]string{"action", outcomeLabel},
	)
	// warmPoolStepSeconds is how long each action took, the lease held throughout.
	warmPoolStepSeconds = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "excalibase_warm_pool_step_seconds",
			Help:    "Duration of serverless warm pool actions in seconds.",
			Buckets: []float64{0.25, 0.5, 1, 2, 5, 10, 30, 60, 120},
		},
		[]string{"action"},
	)
	// warmPoolPlan is what the last pass planned across all servers.
	warmPoolPlan = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "excalibase_warm_pool_plan",
			Help: "The last warm pool pass: databases to warm, kept warm, to cool, and actions deferred by backoff.",
		},
		[]string{"kind"},
	)
)

// WarmPool exports the serverless warm pool's metrics.
type WarmPool struct{}

// ObserveWarmPoolStep counts one action and its duration.
func (WarmPool) ObserveWarmPoolStep(action string, ok bool, took time.Duration) {
	outcome := outcomeOK
	if !ok {
		outcome = outcomeFailed
	}
	warmPoolSteps.WithLabelValues(action, outcome).Inc()
	warmPoolStepSeconds.WithLabelValues(action).Observe(took.Seconds())
}

// SetWarmPoolPlan exports the last pass's plan.
func (WarmPool) SetWarmPoolPlan(warm, keep, cool, deferred int) {
	warmPoolPlan.WithLabelValues("warm").Set(float64(warm))
	warmPoolPlan.WithLabelValues("keep").Set(float64(keep))
	warmPoolPlan.WithLabelValues("cool").Set(float64(cool))
	warmPoolPlan.WithLabelValues("deferred").Set(float64(deferred))
}

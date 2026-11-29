package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	dto "github.com/prometheus/client_model/go"
)

// freeLimitsUnenforced is 1 while plan limits are on but the platform cannot hold apps to them.
var freeLimitsUnenforced = promauto.NewGaugeVec(
	prometheus.GaugeOpts{
		Name: "excalibase_free_limits_unenforced",
		Help: "1 while FEATURE_FREELIMITS is on but the platform cannot enforce a limit; the reason label says why.",
	},
	[]string{"reason"},
)

// SetFreeLimitsUnenforced marks, or clears, a reason the plan limits are not enforced.
func SetFreeLimitsUnenforced(reason string, unenforced bool) {
	value := 0.0
	if unenforced {
		value = 1.0
	}
	freeLimitsUnenforced.WithLabelValues(reason).Set(value)
}

// FreeLimitsUnenforced reports the gauge for a reason, for a test.
func FreeLimitsUnenforced(reason string) bool {
	var sample dto.Metric
	if err := freeLimitsUnenforced.WithLabelValues(reason).Write(&sample); err != nil {
		return false
	}
	return sample.GetGauge().GetValue() == 1
}

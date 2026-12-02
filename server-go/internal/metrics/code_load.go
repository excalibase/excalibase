package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// codeLoadReconciles counts what the code-load reconcile did with an app it found loading outside code (EXC-844).
var codeLoadReconciles = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "excalibase_code_load_reconcile_total",
		Help: "Apps found loading outside code, by outcome: stopped, stop_failed or held_back (circuit breaker).",
	},
	[]string{"outcome"},
)

// CodeLoadReconciled records one app's outcome.
func CodeLoadReconciled(outcome string) { codeLoadReconciles.WithLabelValues(outcome).Inc() }

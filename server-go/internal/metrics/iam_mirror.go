package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// IAM mirror drift kinds.
const (
	IAMMirrorMissing = "missing"
	IAMMirrorStale   = "stale"
)

// IAM mirror reconcile outcomes; incomplete means rows were still wrong at the deadline.
const (
	IAMMirrorOK         = "ok"
	IAMMirrorFailed     = "failed"
	IAMMirrorIncomplete = "incomplete"
)

const iamMirrorOutcomeLabel = "outcome"

var iamMirrorDrift = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "excalibase_iam_mirror_drift_total",
		Help: "Mirror attachments the start-up reconcile found out of step with the members' roles, by kind: missing or stale.",
	},
	[]string{"kind"},
)

var iamMirrorReconciles = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "excalibase_iam_mirror_reconcile_total",
		Help: "Start-up IAM mirror reconciles, by outcome: ok, failed, or incomplete (rows still wrong at the deadline).",
	},
	[]string{iamMirrorOutcomeLabel},
)

// IAMMirrorDrift records the drift one reconcile found before it repaired.
func IAMMirrorDrift(kind string, count int) { iamMirrorDrift.WithLabelValues(kind).Add(float64(count)) }

// IAMMirrorReconciled records how one reconcile ended.
func IAMMirrorReconciled(outcome string) { iamMirrorReconciles.WithLabelValues(outcome).Inc() }

// IAMMirrorReconcileOutcome is the counter behind one outcome, for tests to read.
func IAMMirrorReconcileOutcome(outcome string) prometheus.Counter {
	return iamMirrorReconciles.WithLabelValues(outcome)
}

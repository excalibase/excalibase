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

const iamMirrorOutcomeLabel = "outcome"

var iamMirrorDrift = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "excalibase_iam_mirror_drift_total",
		Help: "Mirror attachments the start-up reconcile found out of step with org_members, by kind: missing or stale.",
	},
	[]string{"kind"},
)

var iamMirrorReconciles = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "excalibase_iam_mirror_reconcile_total",
		Help: "Start-up IAM mirror reconciles, by outcome: ok or failed.",
	},
	[]string{iamMirrorOutcomeLabel},
)

// IAMMirrorDrift records the drift one reconcile found before it repaired.
func IAMMirrorDrift(kind string, count int) { iamMirrorDrift.WithLabelValues(kind).Add(float64(count)) }

// IAMMirrorReconciled records how one reconcile ended.
func IAMMirrorReconciled(outcome string) { iamMirrorReconciles.WithLabelValues(outcome).Inc() }

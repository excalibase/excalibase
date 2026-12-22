package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// watcherImageRolls counts what the watcher image reconcile did with a project whose realtime watcher ran another image than the configured one (EXC-1156).
var watcherImageRolls = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "excalibase_watcher_image_roll_total",
		Help: "Tenant watchers found on another image than configured, by outcome: rolled, failed or still_stale (the pods kept the old image after the redeploy).",
	},
	[]string{outcomeLabel},
)

// The outcomes of a watcher image roll.
const (
	WatcherRollDone       = "rolled"
	WatcherRollFailed     = "failed"
	WatcherRollStillStale = "still_stale"
)

// WatcherImageRolled records one project's outcome.
func WatcherImageRolled(outcome string) { watcherImageRolls.WithLabelValues(outcome).Inc() }

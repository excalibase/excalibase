package service

import (
	"context"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// connectionsUnreadable is what a client reads when the database could not be asked how many sessions it
// has. It says no more than that: the cause (a full database, one that is starting, one that is down) is not
// known from here.
const connectionsUnreadable = "The database did not answer how many connections are in use. It may be out of free connections."

const (
	backendsMetric    = "cnpg_backends_total"
	collectorUpMetric = "cnpg_collector_up"
	maxConnsKey       = "cnpg_pg_settings_setting{name=\"max_connections\"}"
)

// connectionsAnswered says whether one exporter read holds a connection count. The exporter's own session is
// always counted when it could read, so a read with no backends series, or one that says the collector is
// down, was made without a connection to the database: its zero is a missing figure, not an empty database.
func connectionsAnswered(labeled map[string]float64) bool {
	for key, value := range labeled {
		if strings.HasPrefix(key, collectorUpMetric) && value == 0 {
			return false
		}
	}
	for key := range labeled {
		if strings.HasPrefix(key, backendsMetric) {
			return true
		}
	}
	return false
}

// collectConnections fills the connection figures from the primary's read and, for a project with copies,
// the other copies'. A primary that could not be asked leaves the figures null with a reason, never 0.
// ConnectionsUsedPercent is the busiest copy's sessions against max_connections, which every copy shares.
func (s *MetricsService) collectConnections(ctx context.Context, inst *domain.DatabaseInstance, tierInstances int, primary map[string]float64, metrics *domain.DatabaseMetrics) {
	limit, hasLimit := primary[maxConnsKey]
	if hasLimit {
		metrics.MaxConnections = intPtr(int(limit))
	}
	if !connectionsAnswered(primary) {
		reason := connectionsUnreadable
		metrics.ConnectionsUnavailableReason = &reason
		s.lookAtPostgres(ctx, inst, inst.Infra.PostgresPrimaryPod(), metrics)
		s.lookAtCopies(ctx, inst, tierInstances, metrics)
		return
	}
	total, busiest := sumMetric(primary, backendsMetric), sumMetric(primary, backendsMetric)
	for i := 2; i <= tierInstances; i++ {
		replicaRaw, err := s.execMetricsFetch(ctx, inst.Namespace, inst.Infra.PostgresPod(i))
		if err != nil {
			continue
		}
		labeled := parseLabeledMetrics(replicaRaw)
		if !connectionsAnswered(labeled) {
			s.lookAtPostgres(ctx, inst, inst.Infra.PostgresPod(i), metrics)
			continue
		}
		own := sumMetric(labeled, backendsMetric)
		total += own
		busiest = max(busiest, own)
	}
	metrics.ActiveConnections = intPtr(total)
	metrics.IdleConnections = intPtr(sumMetricFiltered(primary, backendsMetric, "\"idle\""))
	if hasLimit && limit > 0 {
		noteShare(metrics, float64(busiest*100)/limit)
	}
}

// noteShare keeps the busiest server's share.
func noteShare(metrics *domain.DatabaseMetrics, share float64) {
	if metrics.ConnectionsUsedPercent == nil || *metrics.ConnectionsUsedPercent < share {
		metrics.ConnectionsUsedPercent = &share
	}
}

// lookAtCopies asks the other servers of a project whose first one gave no figure.
func (s *MetricsService) lookAtCopies(ctx context.Context, inst *domain.DatabaseInstance, tierInstances int, metrics *domain.DatabaseMetrics) {
	for i := 2; i <= tierInstances; i++ {
		s.lookAtPostgres(ctx, inst, inst.Infra.PostgresPod(i), metrics)
	}
}

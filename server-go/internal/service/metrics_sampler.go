package service

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// metricsRetention is how long sampled metrics are kept.
const metricsRetention = 7 * 24 * time.Hour

// sampleTimeout bounds one database's sample, so a stuck pod cannot stall the rest.
const sampleTimeout = 20 * time.Second

// defaultHistoryPoints is a history read that names no limit.
const defaultHistoryPoints = 50

// MetricsHistory keeps sampled metrics: the platform DB's database_metrics table.
type MetricsHistory interface {
	AppendMetrics(ctx context.Context, m *domain.DatabaseMetrics) error
	// GetMetricsHistory answers newest first.
	GetMetricsHistory(ctx context.Context, projectID string, limit int) ([]domain.DatabaseMetrics, error)
	PruneMetricsBefore(ctx context.Context, cutoff time.Time) error
}

// RequestSampler takes the per-project request sample (EXC-656).
type RequestSampler interface {
	Sample(ctx context.Context)
}

// SetRequestSampler adds the request sample to every tick.
func (s *MetricsService) SetRequestSampler(sampler RequestSampler) {
	s.requests = sampler
}

// SetHistory keeps metrics in the table, sampled by the loop rather than by
// reads of the live endpoint, and checks each sample against the alert thresholds.
func (s *MetricsService) SetHistory(history MetricsHistory, alerts *AlertingService) {
	s.table = history
	s.alerts = alerts
}

// SetClusterSampler adds the cluster's own checks to every tick.
func (s *MetricsService) SetClusterSampler(sampler LoopSampler) { s.cluster = sampler }

// SamplerExited is closed once the sampling loop has returned; nil while none was started.
func (s *MetricsService) SamplerExited() <-chan struct{} { return s.samplerExited }

// StartSampler samples every running database each interval on the leading replica.
func (s *MetricsService) StartSampler(ctx context.Context, leader LeaderChecker, interval time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	exited := make(chan struct{})
	s.samplerExited = exited
	go func() {
		defer close(exited)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.sampleIfLeader(ctx, leader)
			}
		}
	}()
	return cancel
}

func (s *MetricsService) sampleIfLeader(ctx context.Context, leader LeaderChecker) {
	leading, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("metrics sampler: leadership check: %v", err)
		return
	}
	if leading {
		s.SampleAll(ctx)
		s.replicaCheck.start(ctx)
	}
}

// SampleAll records one row per running database, raises or resolves its
// alerts, and drops rows past the retention.
func (s *MetricsService) SampleAll(ctx context.Context) {
	// First: a few HTTP reads, kept on the tick however long the databases take.
	if s.requests != nil {
		s.requests.Sample(ctx)
	}
	if s.host != nil {
		s.host.Sample(ctx)
	}
	if s.cluster != nil {
		s.cluster.Sample(ctx)
	}
	instances, err := s.store.FindAll()
	if err != nil {
		log.Printf("metrics sampler: list projects: %v", err)
		return
	}
	pass := s.down.pass(ctx, instances)
	for _, inst := range instances {
		if !s.sampled(inst) {
			continue
		}
		sampleCtx, cancel := context.WithTimeout(ctx, sampleTimeout)
		metrics := s.collectMetrics(sampleCtx, inst)
		cancel()
		if err := s.table.AppendMetrics(ctx, metrics); err != nil {
			log.Printf("metrics sampler: record %s: %v", inst.ProjectID, err)
		}
		if s.alerts != nil {
			s.nameStrangers(ctx, inst, metrics)
			s.alerts.CheckMetrics(metrics)
		}
		s.tellCustomerOfDisk(ctx, inst, metrics)
		s.readDatabaseCopies(ctx, inst, metrics, pass)
	}
	if s.diskNotices != nil {
		s.diskNotices.ReconcileDisk(ctx)
		s.diskNotices.FlushAsync(ctx)
	}
	if err := s.table.PruneMetricsBefore(ctx, time.Now().Add(-metricsRetention)); err != nil {
		log.Printf("metrics sampler: prune: %v", err)
	}
}

// sampled is a running CNPG or MOCO database on Kubernetes, or a database
// container on a single host whose monitoring is on.
func (s *MetricsService) sampled(inst *domain.DatabaseInstance) bool {
	return inst.Status == "ACTIVE" && !inst.NoDatabase &&
		(inst.DBType == domain.PostgreSQL || inst.DBType == domain.MySQL) &&
		(inst.DeploymentMode != domain.ModeDocker || s.singleHostSampled(inst))
}

// tableHistory is the table's newest rows for a project, oldest first.
func (s *MetricsService) tableHistory(ctx context.Context, projectID string, limit int) (*domain.MetricsHistory, error) {
	if limit <= 0 {
		limit = defaultHistoryPoints
	}
	rows, err := s.table.GetMetricsHistory(ctx, projectID, limit)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return &domain.MetricsHistory{ProjectID: projectID, Metrics: cleanReasons(rows), TotalPoints: len(rows)}, nil
}

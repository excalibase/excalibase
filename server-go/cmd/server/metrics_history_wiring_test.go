package main

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// The wiring finds the tables by asserting the platform store; a renamed
// method would otherwise switch history and alerts back to the pod's disk.
var _ metricsTable = (*pgstore.Store)(nil)

type tablePlatformStore struct {
	storage.PlatformStore
	samples []domain.DatabaseMetrics
	alerts  []domain.Alert
}

func (f *tablePlatformStore) AppendMetrics(_ context.Context, m *domain.DatabaseMetrics) error {
	f.samples = append(f.samples, *m)
	return nil
}

func (f *tablePlatformStore) GetMetricsHistory(context.Context, string, int) ([]domain.DatabaseMetrics, error) {
	return f.samples, nil
}

func (f *tablePlatformStore) PruneMetricsBefore(context.Context, time.Time) error { return nil }

func (f *tablePlatformStore) SaveAlert(_ context.Context, a *domain.Alert) error {
	f.alerts = append(f.alerts, *a)
	return nil
}

func (f *tablePlatformStore) GetActiveAlerts(context.Context) ([]domain.Alert, error) {
	return f.alerts, nil
}

func (f *tablePlatformStore) GetActiveAlertsForProject(context.Context, string) ([]domain.Alert, error) {
	return f.alerts, nil
}

func (f *tablePlatformStore) GetAlertHistory(context.Context, int) ([]domain.Alert, error) {
	return f.alerts, nil
}

func TestMetricsHistoryIsKeptInThePlatformDBOnKubernetes(t *testing.T) {
	table := &tablePlatformStore{samples: []domain.DatabaseMetrics{{ProjectID: "p1"}}}
	metrics := service.NewMetricsService(fakestore.NewInstances(), k8s.NewMockClient(), t.TempDir())
	alerts := service.NewAlertingService(t.TempDir())

	t.Cleanup(wireMetricsHistory(config.AppConfig{}, table, k8s.NewMockClient(), metrics, alerts, nil, nil))

	history, err := metrics.GetMetricsHistory(context.Background(), "p1", 10)
	if err != nil || history.TotalPoints != 1 {
		t.Fatalf("history = %+v, err = %v; want the table's sample", history, err)
	}
	alerts.AddAlert(domain.Alert{ID: "a1", ProjectID: "p1"})
	if len(table.alerts) != 1 {
		t.Fatal("the alert was not saved to the table")
	}
}

func TestASingleHostKeepsAlertsAndSamplesInThePlatformDB(t *testing.T) {
	table := &tablePlatformStore{samples: []domain.DatabaseMetrics{{ProjectID: "p1"}}}
	metrics := service.NewMetricsService(fakestore.NewInstances(), nil, t.TempDir())
	alerts := service.NewAlertingService(t.TempDir())

	t.Cleanup(wireMetricsHistory(config.AppConfig{ProvisionerMode: "docker"}, table, nil, metrics, alerts, nil, nil))

	if history, _ := metrics.GetMetricsHistory(context.Background(), "p1", 10); history.TotalPoints != 1 {
		t.Fatalf("history = %+v, want the table's sample", history)
	}
	alerts.AddAlert(domain.Alert{ID: "a1", ProjectID: "p1"})
	if len(table.alerts) != 1 {
		t.Fatal("the alert was not saved to the table")
	}
}

// A platform store without the tables leaves history and alerts on disk.
func TestMetricsHistoryWiringNeedsTheTables(t *testing.T) {
	metrics := service.NewMetricsService(fakestore.NewInstances(), k8s.NewMockClient(), t.TempDir())
	alerts := service.NewAlertingService(t.TempDir())
	var bare storage.PlatformStore
	t.Cleanup(wireMetricsHistory(config.AppConfig{}, bare, k8s.NewMockClient(), metrics, alerts, nil, nil))
	alerts.AddAlert(domain.Alert{ID: "a1", ProjectID: "p1"})
	if got := alerts.GetActiveAlerts(); len(got) != 1 {
		t.Fatalf("active = %+v, want the alert kept in memory", got)
	}
}

// A pod without limits is measured against its tier's row, not a built-in guess.
func TestMetricsReadTierLimitsFromTheTierRows(t *testing.T) {
	body, err := readWiringSource()
	if err != nil {
		t.Fatalf("read the wiring source: %v", err)
	}
	if !strings.Contains(string(body), "metricsSvc.SetTierLimits(provSvc.TierConfig)") {
		t.Error("metrics never learn the tier rows")
	}
}

// EXC-673: a single host samples into the platform DB, with request targets or without.
func TestASingleHostWithRequestChartsSamplesIntoThePlatformDB(t *testing.T) {
	table := &tablePlatformStore{samples: []domain.DatabaseMetrics{{ProjectID: "p1"}}}
	metrics := service.NewMetricsService(fakestore.NewInstances(), nil, t.TempDir())
	alerts := service.NewAlertingService(t.TempDir())
	requests := service.NewRequestMetricsService(nil, nil, fakestore.NewInstances())
	cfg := config.AppConfig{ProvisionerMode: "docker",
		RequestMetricsTargets: []string{"graphql-metrics:9464"}}

	t.Cleanup(wireMetricsHistory(cfg, table, nil, metrics, alerts, requests, nil))

	if history, _ := metrics.GetMetricsHistory(context.Background(), "p1", 10); history.TotalPoints != 1 {
		t.Fatalf("history = %+v, want the table's sample", history)
	}
}

// With nothing to scrape the request sample is left out; the databases are still sampled.
func TestASingleHostWithNoRequestTargetsStillSamplesTheDatabases(t *testing.T) {
	table := &tablePlatformStore{samples: []domain.DatabaseMetrics{{ProjectID: "p1"}}}
	metrics := service.NewMetricsService(fakestore.NewInstances(), nil, t.TempDir())
	alerts := service.NewAlertingService(t.TempDir())
	requests := service.NewRequestMetricsService(nil, nil, fakestore.NewInstances())
	cfg := config.AppConfig{ProvisionerMode: "docker"}

	t.Cleanup(wireMetricsHistory(cfg, table, nil, metrics, alerts, requests, nil))

	if history, _ := metrics.GetMetricsHistory(context.Background(), "p1", 10); history.TotalPoints != 1 {
		t.Fatalf("history = %+v, want the table's sample", history)
	}
}

// EXC-888: a sampler a test starts and never stops fires a minute later, in
// whichever test is running then, with that test's half-built services. The
// wiring hands back the way to stop it.
func TestWiringReturnsAStopThatEndsTheSampler(t *testing.T) {
	table := &tablePlatformStore{}
	metrics := service.NewMetricsService(fakestore.NewInstances(), k8s.NewMockClient(), t.TempDir())
	alerts := service.NewAlertingService(t.TempDir())
	before := samplerGoroutines()

	stop := wireMetricsHistory(config.AppConfig{}, table, k8s.NewMockClient(), metrics, alerts, nil, nil)

	running := samplerGoroutines()
	if running <= before {
		t.Fatalf("no sampler started: %d sampler goroutines before, %d after", before, running)
	}
	stop()
	deadline := time.Now().Add(5 * time.Second)
	for samplerGoroutines() >= running && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := samplerGoroutines(); got >= running {
		t.Fatalf("the sampler still runs after stop: %d sampler goroutines, %d with it", got, running)
	}
}

// samplerGoroutines counts only the sampler loops: the whole process count moved with goroutines other tests left
// behind, and the check failed at random.
func samplerGoroutines() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return strings.Count(string(buf[:n]), "(*MetricsService).StartSampler.func1(")
		}
		buf = make([]byte, 2*len(buf))
	}
}

func TestWiringWithNoLoopReturnsAStopThatIsSafeToCall(t *testing.T) {
	metrics := service.NewMetricsService(fakestore.NewInstances(), nil, t.TempDir())
	alerts := service.NewAlertingService(t.TempDir())
	var bare storage.PlatformStore

	wireMetricsHistory(config.AppConfig{}, bare, nil, metrics, alerts, nil, nil)()
}

func (*tablePlatformStore) LeaderLock(int64) storage.LeaderLock { return fixedLock{leads: true} }

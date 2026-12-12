package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// pooledArchivingCluster is a serverless database asleep in the warm pool and
// hibernated (cold), whose archiving is failing.
func pooledArchivingCluster(name string, since time.Time) *unstructured.Unstructured {
	cluster := archivingCluster(name, "False", since, true)
	cluster.SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	annotations := cluster.GetAnnotations()
	annotations[k8s.FencedInstancesAnnotation] = `["*"]`
	cluster.SetAnnotations(annotations)
	return cluster
}

func pausedWALMonitor(t *testing.T, now *time.Time, paused func(context.Context) (map[string]bool, error)) (*WALArchiveMonitor, *AlertingService) {
	t.Helper()
	l := lister(pooledArchivingCluster("p1", now.Add(-2*time.Hour)))
	monitor, alerts, _ := newWALMonitor(t, l, []string{"ns-p1"}, now)
	monitor.SetPausedNamespaces(paused)
	return monitor, alerts
}

// EXC-994 review of PR 1004, round 3: a pooled database its owner paused runs
// nothing, the same as an always-on paused cluster, so it raises no WAL alert.
func TestWALArchiveMonitor_QuietForAPooledDatabaseItsOwnerPaused(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	monitor, alerts := pausedWALMonitor(t, &now, func(context.Context) (map[string]bool, error) {
		return map[string]bool{"ns-p1": true}, nil
	})
	monitor.Sample(context.Background())
	if got := openMetrics(alerts); len(got) != 0 {
		t.Fatalf("a paused project raised %v", got)
	}
}

// The earlier fix holds: a pooled database asleep in an ACTIVE project still
// reports a real archive failure.
func TestWALArchiveMonitor_StillReportsAPooledDatabaseAsleepInAnActiveProject(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	monitor, alerts := pausedWALMonitor(t, &now, func(context.Context) (map[string]bool, error) {
		return map[string]bool{"ns-other": true}, nil
	})
	monitor.Sample(context.Background())
	if got := openMetrics(alerts); len(got) != 1 {
		t.Fatalf("open %v, want the asleep database's failure", got)
	}
}

// A paused list that cannot be read hides nothing.
func TestWALArchiveMonitor_ReportsWhenThePausedProjectsCannotBeRead(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	monitor, alerts := pausedWALMonitor(t, &now, func(context.Context) (map[string]bool, error) {
		return nil, errors.New("db down")
	})
	monitor.Sample(context.Background())
	if got := openMetrics(alerts); len(got) != 1 {
		t.Fatalf("open %v, want the failure reported", got)
	}
}

func TestPausedNamespaces_OnlyPausingAndPausedProjects(t *testing.T) {
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for id, status := range map[string]string{"live": "ACTIVE", "pausing": string(domain.StatusPausing), "paused": string(domain.StatusPaused), "resuming": "RESUMING"} {
		_ = store.Create(&domain.DatabaseInstance{ProjectID: id, OrgID: "org", Namespace: "ns-" + id, DBType: domain.PostgreSQL,
			DeploymentMode: domain.ModeK8s, Status: status})
	}
	got, err := PausedNamespaces(store)(context.Background())
	if err != nil || len(got) != 2 || !got["ns-pausing"] || !got["ns-paused"] {
		t.Fatalf("paused = %v, err %v", got, err)
	}
	if _, err := PausedNamespaces(failingListStore{store})(context.Background()); err == nil {
		t.Fatal("a failing project list was not reported")
	}
}

// Quiet means hibernated, as for an always-on cluster: a warm pod of a project
// whose pause has not landed yet still reports.
func TestWALArchiveMonitor_ReportsAWarmPooledDatabaseWhilePausing(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	cluster := pooledArchivingCluster("p1", now.Add(-2*time.Hour))
	annotations := cluster.GetAnnotations()
	delete(annotations, "cnpg.io/hibernation")
	cluster.SetAnnotations(annotations)
	monitor, alerts, _ := newWALMonitor(t, lister(cluster), []string{"ns-p1"}, &now)
	monitor.SetPausedNamespaces(func(context.Context) (map[string]bool, error) { return map[string]bool{"ns-p1": true}, nil })
	monitor.Sample(context.Background())
	if got := openMetrics(alerts); len(got) != 1 {
		t.Fatalf("open %v, want the warm database's failure", got)
	}
}

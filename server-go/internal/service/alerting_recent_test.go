package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func raiseAndClose(t *testing.T, svc *AlertingService, project, id string) {
	t.Helper()
	svc.AddAlert(domain.Alert{ID: id, ProjectID: project, Metric: cpuMetric, Severity: "WARNING", Timestamp: &domain.FlexTime{Time: time.Now().Add(-time.Hour)}})
	svc.Track(project, cpuMetric, false, nil)
}

// EXC-1146: a resolved alert keeps the time it was resolved, so Studio can show when it fired and when it ended.
func TestResolveStampsResolvedAtInTheFile(t *testing.T) {
	svc := NewAlertingService(t.TempDir())
	before := time.Now()
	raiseAndClose(t, svc, "p1", "a1")
	got := svc.GetAlertHistoryForProject("p1", 10)
	if len(got) != 1 || !got[0].Resolved || got[0].ResolvedAt == nil || got[0].ResolvedAt.Before(before) {
		t.Fatalf("history %+v, want one resolved alert stamped now", got)
	}
}

func TestResolveStampsResolvedAtInTheStore(t *testing.T) {
	store := newFakeAlertStore()
	svc := NewAlertingService(t.TempDir())
	svc.SetStore(store)
	raiseAndClose(t, svc, "p1", "a1")
	if saved := store.alerts["a1"]; !saved.Resolved || saved.ResolvedAt == nil {
		t.Fatalf("saved %+v, want resolved with a time", saved)
	}
}

func TestProjectHistoryKeepsResolvedAndOpenOfThatProjectOnly(t *testing.T) {
	svc := NewAlertingService(t.TempDir())
	raiseAndClose(t, svc, "p1", "old")
	raiseAndClose(t, svc, "p2", "other")
	svc.AddAlert(domain.Alert{ID: "open", ProjectID: "p1", Metric: memoryMetric, Timestamp: &domain.FlexTime{Time: time.Now()}})
	got := svc.GetAlertHistoryForProject("p1", 10)
	if len(got) != 2 || got[0].ID != "open" || got[1].ID != "old" {
		t.Fatalf("history %+v, want the newest first and only p1", got)
	}
	if cut := svc.GetAlertHistoryForProject("p1", 1); len(cut) != 1 || cut[0].ID != "open" {
		t.Fatalf("limit 1 gave %+v", cut)
	}
	if active := svc.GetActiveAlertsForProject("p1"); len(active) != 1 || active[0].ID != "open" {
		t.Fatalf("active %+v: a resolved alert must leave the open list", active)
	}
}

func TestProjectHistoryFromAStoreWithoutAProjectRead(t *testing.T) {
	store := newFakeAlertStore()
	svc := NewAlertingService(t.TempDir())
	svc.SetStore(store)
	raiseAndClose(t, svc, "p1", "a1")
	raiseAndClose(t, svc, "p2", "b1")
	got := svc.GetAlertHistoryForProject("p1", 10)
	if len(got) != 1 || got[0].ID != "a1" || got[0].ResolvedAt == nil {
		t.Fatalf("history %+v", got)
	}
	_ = context.Background()
}

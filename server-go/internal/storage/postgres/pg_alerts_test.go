//go:build integration

package postgres

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1146: the time an alert closed survives the table, and one project's history reads on its own.
func TestAlertResolvedAtAndProjectHistory(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()
	fired := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	closed := fired.Add(30 * time.Minute)
	for _, a := range []domain.Alert{
		{ID: "r1", ProjectID: "db1", Metric: "cpuUsagePercent", Timestamp: &domain.FlexTime{Time: fired}},
		{ID: "o1", ProjectID: "db1", Metric: "memoryUsagePercent", Timestamp: &domain.FlexTime{Time: fired.Add(time.Minute)}},
		{ID: "x1", ProjectID: "db2", Metric: "cpuUsagePercent", Timestamp: &domain.FlexTime{Time: fired}},
	} {
		a := a
		if err := store.SaveAlert(ctx, &a); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveAlert(ctx, &domain.Alert{ID: "r1", ProjectID: "db1", Metric: "cpuUsagePercent", Resolved: true,
		Timestamp: &domain.FlexTime{Time: fired}, ResolvedAt: &domain.FlexTime{Time: closed}}); err != nil {
		t.Fatal(err)
	}
	hist, err := store.GetAlertHistoryForProject(ctx, "db1", 10)
	if err != nil || len(hist) != 2 || hist[0].ID != "o1" || hist[1].ID != "r1" {
		t.Fatalf("history %+v %v, want o1 then r1 and no other project", hist, err)
	}
	if hist[0].ResolvedAt != nil || hist[1].ResolvedAt == nil || !hist[1].ResolvedAt.Time.Equal(closed) {
		t.Fatalf("resolvedAt %+v %+v", hist[0].ResolvedAt, hist[1].ResolvedAt)
	}
}

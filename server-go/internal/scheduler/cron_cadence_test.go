//go:build integration

package scheduler

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// A one-minute job runs every minute: a sweep that comes a little late, then a little early, neither skips
// a minute nor drifts the runs apart.
func TestAOneMinuteJobIsQueuedEveryMinuteAcrossLateAndEarlySweeps(t *testing.T) {
	// How late each sweep is against a steady sixty-second beat.
	lateBy := []time.Duration{900, 100, 700, 50, 1500, 0, 800, 200, 1200, 10, 600, 300}
	for kind, schedule := range map[string]string{
		"interval": `{"kind":"interval","minutes":1}`,
		"cron":     `{"kind":"cron","expression":"* * * * *"}`,
	} {
		t.Run(kind, func(t *testing.T) { assertQueuedEveryMinute(t, schedule, lateBy) })
	}
}

// assertQueuedEveryMinute sweeps once a minute, each sweep lateBy[i] milliseconds after the beat.
func assertQueuedEveryMinute(t *testing.T, schedule string, lateBy []time.Duration) {
	t.Helper()
	db, teardown := setupSchedulerPG(t)
	defer teardown()
	if _, err := db.Exec(`INSERT INTO excalibase.excalibase_cron_jobs
		(name, project_id, module_name, export_name, args, schedule, last_enqueued_at)
		VALUES ('beat', $1, 'jobs', 'run', '{}', $2::jsonb, NULL)`, sweepProject, schedule); err != nil {
		t.Fatalf("seed cron: %v", err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var now time.Time
	id := 0
	cr := NewCronRunner(CronRunnerConfig{DB: db, ProjectID: sweepProject, Functions: allModules{},
		Now:   func() time.Time { return now },
		IDGen: func() (string, error) { id++; return fmt.Sprintf("task-%d", id), nil }})
	for i, late := range lateBy {
		now = start.Add(time.Duration(i)*time.Minute + late*time.Millisecond)
		if err := cr.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	var queued int
	var widest float64
	if err := db.QueryRow(`SELECT count(*), coalesce(max(gap), 0) FROM (
		SELECT extract(epoch FROM scheduled_for - lag(scheduled_for) OVER (ORDER BY scheduled_for)) AS gap
		FROM excalibase.excalibase_scheduled_functions) g`).Scan(&queued, &widest); err != nil {
		t.Fatal(err)
	}
	if queued != len(lateBy) || widest != 60 {
		t.Fatalf("%d runs queued by %d sweeps, widest gap %vs; want one a minute", queued, len(lateBy), widest)
	}
}

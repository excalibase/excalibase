//go:build integration

package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"
)

const sweepProject = "proj_a"

func seedDailyCron(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO excalibase.excalibase_cron_jobs
		(name, project_id, module_name, export_name, args, schedule, last_enqueued_at)
		VALUES ($1, $2, 'jobs', 'run', '{}', '{"kind":"daily","hourUTC":3,"minuteUTC":0}'::jsonb, NULL)`,
		name, sweepProject); err != nil {
		t.Fatalf("seed cron: %v", err)
	}
}

func countTasks(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM excalibase.excalibase_scheduled_functions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Two runners that both read a job before either enqueues it must not both
// enqueue it. Their id generators rendezvous, so both have read the row by the
// time the first one writes.
func TestTwoCronRunnersThatReadTheSameJobEnqueueItOnce(t *testing.T) {
	db, teardown := setupSchedulerPG(t)
	defer teardown()
	seedDailyCron(t, db, "digest")
	var wg sync.WaitGroup
	gate := make(chan struct{})
	var once sync.Once
	var arrived sync.WaitGroup
	arrived.Add(2)
	rendezvous := func() (string, error) {
		arrived.Done()
		go func() { arrived.Wait(); once.Do(func() { close(gate) }) }()
		select {
		case <-gate:
		case <-time.After(300 * time.Millisecond):
		}
		return base32RandID()
	}
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cr := NewCronRunner(CronRunnerConfig{DB: db, ProjectID: sweepProject, Functions: allModules{}, IDGen: rendezvous})
			if err := cr.Tick(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := countTasks(t, db); n != 1 {
		t.Fatalf("%d tasks enqueued for one due job, want 1", n)
	}
}

func TestACronSweepReportsWhatItEnqueuedAndWhenToLookAgain(t *testing.T) {
	db, teardown := setupSchedulerPG(t)
	defer teardown()
	seedDailyCron(t, db, "digest")
	cr := NewCronRunner(CronRunnerConfig{DB: db, ProjectID: sweepProject, Functions: allModules{}})
	first, err := cr.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var scheduledFor time.Time
	if err := db.QueryRow(`SELECT scheduled_for FROM excalibase.excalibase_scheduled_functions`).Scan(&scheduledFor); err != nil {
		t.Fatal(err)
	}
	if !first.Enqueued.Equal(scheduledFor) || !first.Next.Equal(scheduledFor) {
		t.Fatalf("sweep %+v, want Enqueued and Next at the enqueued task's %v", first, scheduledFor)
	}
	second, err := cr.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !second.Enqueued.IsZero() || !second.Next.Equal(scheduledFor) {
		t.Fatalf("second sweep %+v, want nothing enqueued and Next still %v", second, scheduledFor)
	}
}

// Postgres keeps microseconds. A due time clipped to now + the minimum interval
// carries the clock's nanoseconds, so the sweep must report the time the row
// holds. An interval finer than the minimum is always clipped that way
// (excalibase #1094).
func TestACronSweepReportsTheMicrosecondTheRowHolds(t *testing.T) {
	db, teardown := setupSchedulerPG(t)
	defer teardown()
	if _, err := db.Exec(`INSERT INTO excalibase.excalibase_cron_jobs
		(name, project_id, module_name, export_name, args, schedule, last_enqueued_at)
		VALUES ('fast', $1, 'jobs', 'run', '{}', '{"kind":"interval","seconds":1}'::jsonb, NULL)`, sweepProject); err != nil {
		t.Fatalf("seed cron: %v", err)
	}
	now := time.Date(2026, 12, 19, 2, 59, 30, 123456789, time.UTC)
	cr := NewCronRunner(CronRunnerConfig{DB: db, ProjectID: sweepProject, Functions: allModules{}, Now: func() time.Time { return now }})
	sweep, err := cr.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var scheduledFor time.Time
	if err := db.QueryRow(`SELECT scheduled_for FROM excalibase.excalibase_scheduled_functions`).Scan(&scheduledFor); err != nil {
		t.Fatal(err)
	}
	if !sweep.Enqueued.Equal(scheduledFor) || !sweep.Next.Equal(scheduledFor) {
		t.Fatalf("sweep %+v, want Enqueued and Next at the row's %v", sweep, scheduledFor)
	}
}

func TestNextTaskDueIsTheEarliestPendingOrTheClaimLeaseOfARunningTask(t *testing.T) {
	db, teardown := setupSchedulerPG(t)
	defer teardown()
	ctx := context.Background()
	if due, ok, err := NextTaskDue(ctx, db, time.Minute); err != nil || ok {
		t.Fatalf("empty table: due=%v ok=%v err=%v", due, ok, err)
	}
	soon, later := time.Now().Add(time.Minute).UTC().Truncate(time.Microsecond), time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	for id, at := range map[string]time.Time{"later": later, "soon": soon} {
		if _, err := db.Exec(`INSERT INTO excalibase.excalibase_scheduled_functions
			(id, project_id, module_name, export_name, args, scheduled_for, status) VALUES ($1,$2,'m','e','{}',$3,'pending')`,
			id, sweepProject, at); err != nil {
			t.Fatal(err)
		}
	}
	due, ok, err := NextTaskDue(ctx, db, time.Minute)
	if err != nil || !ok || !due.Equal(soon) {
		t.Fatalf("due=%v ok=%v err=%v, want %v", due, ok, err, soon)
	}
	if _, err := db.Exec(`INSERT INTO excalibase.excalibase_scheduled_functions
		(id, project_id, module_name, export_name, args, scheduled_for, status, claimed_at)
		VALUES ('run',$1,'m','e','{}',now(),'running',now() - interval '50 seconds')`, sweepProject); err != nil {
		t.Fatal(err)
	}
	due, _, _ = NextTaskDue(ctx, db, time.Minute)
	if !due.Before(soon) || due.Before(time.Now().Add(-time.Second)) {
		t.Fatalf("due=%v, want about 10s from now for the running task's lease", due)
	}
}

func TestASweepCountsAJobItCouldNotEnqueue(t *testing.T) {
	db, teardown := setupSchedulerPG(t)
	defer teardown()
	seedDailyCron(t, db, "digest")
	cr := NewCronRunner(CronRunnerConfig{DB: db, ProjectID: sweepProject, Functions: allModules{},
		IDGen: func() (string, error) { return "", errors.New("entropy exhausted") }})
	sweep, err := cr.Sweep(context.Background())
	if err != nil || sweep.Failures != 1 || !sweep.Enqueued.IsZero() {
		t.Fatalf("sweep %+v err %v, want one failure and nothing enqueued", sweep, err)
	}
	if n := countTasks(t, db); n != 0 {
		t.Fatalf("%d tasks enqueued by a failing runner", n)
	}
}

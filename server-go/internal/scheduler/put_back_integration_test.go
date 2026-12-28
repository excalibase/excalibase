//go:build integration

package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

// EXC-1368: a task another worker finished while this one was judging it stays
// finished, or it would run twice.
func TestWorker_PutBackLeavesARowThatIsNoLongerRunning(t *testing.T) {
	db, teardown := setupSchedulerPG(t)
	defer teardown()
	ctx := context.Background()
	for _, status := range []string{"running", "completed", "failed"} {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO excalibase.excalibase_scheduled_functions
			  (id, project_id, module_name, export_name, args, scheduled_for, status, attempts)
			VALUES ($1, 'proj_a', 'jobs', 'send', '{}', now(), $1, 0)`, status); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	w := NewWorker(WorkerConfig{DB: db, ProjectID: "proj_a", Logger: quietLogger()})
	for id, want := range map[string]string{"running": "pending", "completed": "completed", "failed": "failed"} {
		w.putBack(ctx, pendingRow{ID: id}, errors.New("read not answered"))
		var got string
		if err := db.QueryRowContext(ctx,
			`SELECT status FROM excalibase.excalibase_scheduled_functions WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatalf("select: %v", err)
		}
		if got != want {
			t.Errorf("a %s row after put back: %s, want %s", id, got, want)
		}
	}
}

type unreadableRegistry struct{}

func (unreadableRegistry) HasFunction(_, _ string) (bool, error) { return false, ErrRecordUnreadable }

// expectTask reads the one seeded task.
func expectTask(t *testing.T, db *sql.DB, round int, wantStatus string, wantAttempts int) {
	t.Helper()
	var status string
	var attempts int
	if err := db.QueryRowContext(context.Background(), `SELECT status, attempts
		FROM excalibase.excalibase_scheduled_functions WHERE id = 't'`).Scan(&status, &attempts); err != nil {
		t.Fatalf("select: %v", err)
	}
	if status != wantStatus || attempts != wantAttempts {
		t.Fatalf("round %d: %s with %d attempts, want %s with %d", round, status, attempts, wantStatus, wantAttempts)
	}
}

func tickBoth(t *testing.T, workers [2]*Worker) {
	t.Helper()
	var wg sync.WaitGroup
	for _, w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := w.Tick(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

// EXC-1368: waiting costs a task none of its attempts, with two servers at it,
// and once the record reads again the task runs once.
func TestWorker_ATaskPutBackKeepsItsAttempts(t *testing.T) {
	db, teardown := setupSchedulerPG(t)
	defer teardown()
	if _, err := db.ExecContext(context.Background(), `
		INSERT INTO excalibase.excalibase_scheduled_functions
		  (id, project_id, module_name, export_name, args, scheduled_for, status, attempts)
		VALUES ('t', 'proj_a', 'jobs', 'send', '{}', now(), 'pending', 3)`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var sent atomic.Int32
	workers := func(functions FunctionChecker) (two [2]*Worker) {
		for i := range two {
			two[i] = NewWorker(WorkerConfig{DB: db, ProjectID: "proj_a", Functions: functions, MaxAttempts: 5, Logger: quietLogger(),
				Invoker: funcInvoker(func(context.Context, string, string, string, json.RawMessage) error {
					sent.Add(1)
					return nil
				})})
		}
		return two
	}
	makeDue := func() {
		if _, err := db.ExecContext(context.Background(),
			`UPDATE excalibase.excalibase_scheduled_functions SET scheduled_for = now()`); err != nil {
			t.Fatalf("make due: %v", err)
		}
	}
	unreadable := workers(unreadableRegistry{})
	for round := range 8 {
		tickBoth(t, unreadable)
		expectTask(t, db, round, "pending", 3)
		makeDue()
	}
	tickBoth(t, workers(knownFunctions{modules: map[string]bool{"proj_a/jobs": true}}))
	expectTask(t, db, 8, "completed", 4)
	if n := sent.Load(); n != 1 {
		t.Fatalf("sent %d times, want once", n)
	}
}

//go:build integration

package scheduler

import (
	"context"
	"errors"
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

package scheduler

import (
	"context"
	"errors"
)

// waitingForPlatform is what the tenant reads on a task that is waiting.
const waitingForPlatform = "waiting: the platform could not be read; the task has not run"

// ErrRecordUnreadable is one record that cannot be read while the platform answers.
var ErrRecordUnreadable = errors.New("function record unreadable")

// notJudgedDelaySeconds is how long a task waits when the platform could not be read.
const notJudgedDelaySeconds = 10

// putBackAll is putBack for every task of a batch that was not judged.
func (w *Worker) putBackAll(ctx context.Context, rows []pendingRow, cause error) {
	for _, r := range rows {
		w.putBack(ctx, r, cause)
	}
}

// putBack leaves a task that was never sent for a later tick, with its attempts
// as they were (EXC-1368). The row is the tenant's to read, so it gets fixed
// text and the cause goes to the log.
func (w *Worker) putBack(ctx context.Context, r pendingRow, cause error) {
	w.logger.Printf("scheduler: task %s of %s, function %q, waits: %v", r.ID, w.projectID, r.ModuleName, cause)
	ctx, cancel := outcomeContext(ctx)
	defer cancel()
	if _, err := w.db.ExecContext(ctx, `
		UPDATE excalibase.excalibase_scheduled_functions
		   SET status = 'pending', claimed_at = NULL, last_error = $2,
		       scheduled_for = now() + ($3::int * interval '1 second')
		 WHERE id = $1 AND status = 'running'
	`, r.ID, waitingForPlatform, notJudgedDelaySeconds); err != nil {
		w.logger.Printf("scheduler: put back %s: %v", r.ID, err)
	}
}

// holdFunction puts every due task of a function whose record cannot be read back at once (EXC-1389), so they
// wait together instead of filling round after round ahead of the project's other tasks.
func (w *Worker) holdFunction(ctx context.Context, moduleName string) {
	ctx, cancel := outcomeContext(ctx)
	defer cancel()
	if _, err := w.db.ExecContext(ctx, `
		UPDATE excalibase.excalibase_scheduled_functions
		   SET last_error = $3, scheduled_for = now() + ($4::int * interval '1 second')
		 WHERE project_id = $1 AND module_name = $2 AND status = 'pending' AND scheduled_for <= now()
	`, w.projectID, moduleName, waitingForPlatform, notJudgedDelaySeconds); err != nil {
		w.logger.Printf("scheduler: hold the tasks of %s, function %q: %v", w.projectID, moduleName, err)
	}
}

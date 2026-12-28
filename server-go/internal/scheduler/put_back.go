package scheduler

import "context"

// waitingForPlatform is what the tenant reads on a task that is waiting.
const waitingForPlatform = "waiting: the platform could not be read; the task has not run"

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
	w.logger.Printf("scheduler: task %s of %s waits: %v", r.ID, w.projectID, cause)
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

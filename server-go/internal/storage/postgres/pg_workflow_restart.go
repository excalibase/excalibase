package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
)

const (
	executionWorkflowSQL = `SELECT workflow_id, restart_count FROM workflow_executions WHERE project_id = $1 AND id = $2`
	reopenExecutionSQL   = `UPDATE workflow_executions SET state = $3, restart_count = restart_count + 1, error_summary = '', ended_at = NULL, deadline_at = $4 WHERE project_id = $1 AND id = $2`
	// The attempts keep counting; the task gets its tries again on top of them.
	reopenTaskRunSQL = `UPDATE workflow_task_runs SET state = $3, state_reason = '', error_message = '', outputs = NULL, ended_at = NULL, available_at = NOW(), max_attempts = attempt_count + $4 WHERE project_id = $1 AND id = $2`
)

// RestartExecution reopens an ended run. It takes the workflow's lock first, as
// starting a run does, so that both are counted against the same limit.
func (s *Store) RestartExecution(ctx context.Context, projectID, executionID string,
	fn func(model.Snapshot, []model.ActiveExecution) (model.Restart, error),
) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error { return restartRun(ctx, tx, projectID, executionID, fn) })
	for _, refusal := range []error{model.ErrNotFound, model.ErrNotRestartable, model.ErrRestartLimit, model.ErrConcurrencyLimit} {
		if errors.Is(err, refusal) {
			return err
		}
	}
	if err != nil {
		return fmt.Errorf("restart workflow execution: %w", err)
	}
	return nil
}

func restartRun(ctx context.Context, tx *sql.Tx, projectID, executionID string,
	fn func(model.Snapshot, []model.ActiveExecution) (model.Restart, error),
) error {
	workflowID, _, err := restartable(ctx, tx, projectID, executionID)
	if err != nil {
		return err
	}
	if err := lockWorkflow(ctx, tx, lockLiveWorkflowSQL, projectID, workflowID); err != nil {
		return err
	}
	snapshot, err := lockSnapshot(ctx, tx, projectID, executionID)
	if err != nil {
		return err
	}
	// Read again under the workflow's lock, which every restart holds.
	if _, restarts, err := restartable(ctx, tx, projectID, executionID); err != nil {
		return err
	} else if restarts >= model.MaxRestarts {
		return model.ErrRestartLimit
	}
	active, err := activeExecutions(ctx, tx, projectID, workflowID)
	if err != nil {
		return err
	}
	restart, err := fn(snapshot, active)
	if err != nil {
		return err
	}
	return reopenRun(ctx, tx, snapshot, restart)
}

// restartable says which workflow a run is of and how often it was restarted.
func restartable(ctx context.Context, tx *sql.Tx, projectID, executionID string) (string, int, error) {
	var workflowID string
	var restarts int
	err := tx.QueryRowContext(ctx, executionWorkflowSQL, projectID, executionID).Scan(&workflowID, &restarts)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, model.ErrNotFound
	}
	return workflowID, restarts, err
}

func reopenRun(ctx context.Context, tx *sql.Tx, snapshot model.Snapshot, restart model.Restart) error {
	run := snapshot.Execution
	if _, err := tx.ExecContext(ctx, reopenExecutionSQL, run.ProjectID, run.ID, string(restart.State), restart.DeadlineAt); err != nil {
		return err
	}
	for _, task := range restart.Tasks {
		if _, err := tx.ExecContext(ctx, reopenTaskRunSQL, run.ProjectID, task.ID, string(task.State), task.Tries); err != nil {
			return err
		}
	}
	return writeHistory(ctx, tx, run.ProjectID, run.ID, model.HistoryEntry{
		From: string(run.State), To: string(restart.State), Reason: "restarted", Actor: restart.Actor,
	})
}

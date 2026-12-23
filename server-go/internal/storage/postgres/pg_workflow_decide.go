package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
)

// maxWorkflowLogTail is the bound of workflow_attempts.log_tail.
const maxWorkflowLogTail = 64 * 1024

const (
	// NO KEY UPDATE, not UPDATE: a claim writing history takes a key-share lock
	// on the run, and must not have to wait for the decision that waits for it.
	lockExecutionSQL        = `SELECT id, project_id, workflow_id, revision, state, trigger_kind, trigger_key, trigger_payload, inputs, COALESCE(idempotency_key, ''), deadline_at, started_by, error_summary, created_at, started_at, ended_at FROM workflow_executions WHERE project_id = $1 AND id = $2 FOR NO KEY UPDATE`
	lockTaskRunsSQL         = `SELECT id, project_id, execution_id, task_key, task_type, is_error_handler, iteration_index, state, state_reason, attempt_count, max_attempts, timeout_seconds, allow_failure, available_at, COALESCE(lease_token, ''), lease_expires_at, outputs, error_message, created_at, started_at, ended_at FROM workflow_task_runs WHERE project_id = $1 AND execution_id = $2 ORDER BY position, id FOR NO KEY UPDATE`
	pinnedRevisionSQL       = `SELECT project_id, workflow_id, revision, source_yaml, compiled, checksum, created_by, created_at FROM workflow_revisions WHERE project_id = $1 AND workflow_id = $2 AND revision = $3`
	decideExecutionSQL      = `UPDATE workflow_executions SET state = $3, error_summary = COALESCE(NULLIF($4, ''), error_summary), started_at = CASE WHEN $3 = 'RUNNING' THEN COALESCE(started_at, NOW()) ELSE started_at END, ended_at = CASE WHEN $5 THEN COALESCE(ended_at, NOW()) END WHERE project_id = $1 AND id = $2`
	decideTaskRunSQL        = `UPDATE workflow_task_runs SET state = $3, state_reason = $4, error_message = $5, outputs = COALESCE($6::jsonb, outputs), available_at = COALESCE($7, available_at), attempt_count = attempt_count - $8, lease_token = CASE WHEN $3 = 'RUNNING' THEN lease_token END, lease_expires_at = CASE WHEN $3 = 'RUNNING' THEN lease_expires_at END, ended_at = CASE WHEN $9 THEN COALESCE(ended_at, NOW()) END WHERE project_id = $1 AND id = $2`
	dropWorkflowAttemptSQL  = `DELETE FROM workflow_attempts WHERE project_id = $1 AND task_run_id = $2 AND attempt_no = $3 AND ended_at IS NULL`
	closeWorkflowAttemptSQL = `UPDATE workflow_attempts SET state = $4, error_message = $5, log_tail = $6, ended_at = NOW() WHERE project_id = $1 AND task_run_id = $2 AND attempt_no = $3 AND ended_at IS NULL`
)

// Decide runs fn on a run and its tasks under their row locks and applies what
// it returns in the same transaction. That serialises every decision of one run
// across replicas; an error from fn writes nothing.
func (s *Store) Decide(ctx context.Context, projectID, executionID string, fn func(model.Snapshot) (model.Changes, error)) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		snapshot, err := lockSnapshot(ctx, tx, projectID, executionID)
		if err != nil {
			return err
		}
		changes, err := fn(snapshot)
		if err != nil {
			return err
		}
		return applyChanges(ctx, tx, snapshot, changes)
	})
	if errors.Is(err, model.ErrNotFound) {
		return err
	}
	if err != nil {
		return fmt.Errorf("decide workflow execution: %w", err)
	}
	return nil
}

func lockSnapshot(ctx context.Context, tx *sql.Tx, projectID, executionID string) (model.Snapshot, error) {
	var snapshot model.Snapshot
	var err error
	snapshot.Execution, err = scanExecution(tx.QueryRowContext(ctx, lockExecutionSQL, projectID, executionID))
	if errors.Is(err, sql.ErrNoRows) {
		return snapshot, model.ErrNotFound
	}
	if err != nil {
		return snapshot, err
	}
	snapshot.Tasks, err = queryAll(ctx, tx, scanTaskRun, lockTaskRunsSQL, projectID, executionID)
	if err != nil {
		return snapshot, err
	}
	snapshot.Revision, err = scanWorkflowRevision(tx.QueryRowContext(ctx, pinnedRevisionSQL,
		projectID, snapshot.Execution.WorkflowID, snapshot.Execution.Revision))
	return snapshot, err
}

func applyChanges(ctx context.Context, tx *sql.Tx, snapshot model.Snapshot, changes model.Changes) error {
	actor := changes.Actor
	if actor == "" {
		actor = model.ActorSystem
	}
	tasks := make(map[string]model.TaskRun, len(snapshot.Tasks))
	for _, task := range snapshot.Tasks {
		tasks[task.ID] = task
	}
	for _, change := range changes.Tasks {
		current, ok := tasks[change.ID]
		if !ok {
			return fmt.Errorf("task %q is not part of this execution", change.ID)
		}
		next, err := applyTaskChange(ctx, tx, current, change, actor)
		if err != nil {
			return err
		}
		tasks[change.ID] = next
	}
	return applyExecutionChange(ctx, tx, snapshot.Execution, changes, actor)
}

// applyTaskChange writes one change and returns the task as it now stands.
func applyTaskChange(ctx context.Context, tx *sql.Tx, current model.TaskRun, change model.TaskChange, actor string) (model.TaskRun, error) {
	next := current
	if change.State != "" {
		next.State, next.Reason = change.State, change.Reason
	}
	if change.Error != "" || change.State != "" {
		next.Error = change.Error
	}
	refund, err := settleAttempt(ctx, tx, current, change)
	if err != nil {
		return next, err
	}
	next.Attempts -= refund
	var outputs *string
	if change.Outputs != nil {
		text := string(change.Outputs)
		outputs = &text
	}
	if _, err := tx.ExecContext(ctx, decideTaskRunSQL, current.ProjectID, current.ID, string(next.State), next.Reason,
		next.Error, outputs, change.AvailableAt, refund, next.State.Terminal()); err != nil {
		return next, err
	}
	if next.State == current.State {
		return next, nil
	}
	return next, writeHistory(ctx, tx, current.ProjectID, current.ExecutionID, model.HistoryEntry{
		TaskRunID: current.ID, AttemptNo: current.Attempts, From: string(current.State), To: string(next.State), Reason: next.Reason, Actor: actor,
	})
}

// settleAttempt closes the open attempt row, or removes it when the claim was not
// a try: the next claim takes the same number. It returns the attempts to give back.
func settleAttempt(ctx context.Context, tx *sql.Tx, current model.TaskRun, change model.TaskChange) (int, error) {
	if change.RefundAttempt && current.Attempts > 0 {
		_, err := tx.ExecContext(ctx, dropWorkflowAttemptSQL, current.ProjectID, current.ID, current.Attempts)
		return 1, err
	}
	if change.AttemptState == "" {
		return 0, nil
	}
	_, err := tx.ExecContext(ctx, closeWorkflowAttemptSQL, current.ProjectID, current.ID, current.Attempts,
		change.AttemptState, change.AttemptError, logTailEnd(change.LogTail))
	return 0, err
}

// logTailEnd keeps the last bytes the column takes, on a character boundary.
func logTailEnd(tail string) string {
	if len(tail) <= maxWorkflowLogTail {
		return tail
	}
	return strings.ToValidUTF8(tail[len(tail)-maxWorkflowLogTail:], "")
}

func applyExecutionChange(ctx context.Context, tx *sql.Tx, current model.Execution, changes model.Changes, actor string) error {
	state := changes.ExecutionState
	if state == "" {
		state = current.State
	}
	if state == current.State && changes.ExecutionError == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, decideExecutionSQL, current.ProjectID, current.ID, string(state),
		changes.ExecutionError, state.Terminal()); err != nil {
		return err
	}
	if state == current.State {
		return nil
	}
	return writeHistory(ctx, tx, current.ProjectID, current.ID, model.HistoryEntry{From: string(current.State), To: string(state), Actor: actor})
}

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
)

const (
	defaultWorkflowListLimit = 50
	maxWorkflowListLimit     = 200
)

const (
	lockLiveWorkflowSQL        = `SELECT id FROM workflows WHERE project_id = $1 AND id = $2 AND deleted_at IS NULL FOR UPDATE`
	lockWorkflowSQL            = `SELECT id FROM workflows WHERE project_id = $1 AND id = $2 FOR UPDATE`
	findExecutionByKeySQL      = `SELECT id, project_id, workflow_id, revision, state, trigger_kind, trigger_key, trigger_payload, inputs, COALESCE(idempotency_key, ''), deadline_at, started_by, error_summary, created_at, started_at, ended_at FROM workflow_executions WHERE project_id = $1 AND workflow_id = $2 AND idempotency_key = $3`
	activeExecutionsSQL        = `SELECT id, state, created_at FROM workflow_executions WHERE project_id = $1 AND workflow_id = $2 AND ended_at IS NULL ORDER BY created_at, id`
	insertExecutionSQL         = `INSERT INTO workflow_executions (id, project_id, workflow_id, revision, state, trigger_kind, trigger_key, trigger_payload, inputs, idempotency_key, deadline_at, started_by, started_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, NULLIF($10, ''), $11, $12, CASE WHEN $5 = 'RUNNING' THEN NOW() END) RETURNING id, project_id, workflow_id, revision, state, trigger_kind, trigger_key, trigger_payload, inputs, COALESCE(idempotency_key, ''), deadline_at, started_by, error_summary, created_at, started_at, ended_at`
	insertTaskRunSQL           = `INSERT INTO workflow_task_runs (id, project_id, execution_id, task_key, task_type, is_error_handler, iteration_index, position, state, max_attempts, timeout_seconds, allow_failure) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`
	insertWorkflowHistorySQL   = `INSERT INTO workflow_state_history (project_id, execution_id, task_run_id, attempt_no, from_state, to_state, reason, actor) VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, 0), $5, $6, $7, $8)`
	promoteExecutionSQL        = `UPDATE workflow_executions SET state = 'RUNNING', started_at = NOW() WHERE project_id = $1 AND workflow_id = $2 AND id = $3 AND state = 'QUEUED'`
	getExecutionSQL            = `SELECT id, project_id, workflow_id, revision, state, trigger_kind, trigger_key, trigger_payload, inputs, COALESCE(idempotency_key, ''), deadline_at, started_by, error_summary, created_at, started_at, ended_at FROM workflow_executions WHERE project_id = $1 AND id = $2`
	listExecutionsSQL          = `SELECT id, project_id, workflow_id, revision, state, trigger_kind, trigger_key, trigger_payload, inputs, COALESCE(idempotency_key, ''), deadline_at, started_by, error_summary, created_at, started_at, ended_at FROM workflow_executions WHERE project_id = $1 AND ($2 = '' OR workflow_id = $2) AND ($3 = '' OR state = $3) AND ($4 = '' OR trigger_kind = $4) AND ($5::timestamptz IS NULL OR created_at >= $5) AND ($6::timestamptz IS NULL OR created_at <= $6) ORDER BY created_at DESC, id DESC LIMIT $7`
	listTaskRunsSQL            = `SELECT id, project_id, execution_id, task_key, task_type, is_error_handler, iteration_index, state, state_reason, attempt_count, max_attempts, timeout_seconds, allow_failure, available_at, COALESCE(lease_token, ''), lease_expires_at, outputs, error_message, created_at, started_at, ended_at FROM workflow_task_runs WHERE project_id = $1 AND execution_id = $2 ORDER BY position, id`
	listAttemptsSQL            = `SELECT task_run_id, attempt_no, state, error_message, log_tail, started_at, ended_at FROM workflow_attempts WHERE project_id = $1 AND task_run_id = $2 ORDER BY attempt_no`
	listExecutionAttemptsSQL   = `SELECT a.task_run_id, a.attempt_no, a.state, a.error_message, a.log_tail, a.started_at, a.ended_at FROM workflow_attempts a JOIN workflow_task_runs t ON t.project_id = a.project_id AND t.id = a.task_run_id WHERE a.project_id = $1 AND t.execution_id = $2 ORDER BY a.task_run_id, a.attempt_no`
	listWorkflowHistorySQL     = `SELECT id, COALESCE(task_run_id, ''), COALESCE(attempt_no, 0), from_state, to_state, reason, actor, at FROM workflow_state_history WHERE project_id = $1 AND execution_id = $2 ORDER BY id`
	workflowExecutionExistsSQL = `SELECT EXISTS (SELECT 1 FROM workflow_executions WHERE project_id = $1 AND id = $2)`
	workflowTaskRunExistsSQL   = `SELECT EXISTS (SELECT 1 FROM workflow_task_runs WHERE project_id = $1 AND id = $2)`
)

// StartExecution inserts a run, its tasks and their history in one transaction,
// holding the workflow row so concurrency decisions take turns. A taken
// idempotency key returns the run that has it, with created false.
func (s *Store) StartExecution(ctx context.Context, n model.NewExecution, admit func([]model.ActiveExecution) model.Admission) (model.Execution, bool, error) {
	var execution model.Execution
	created := false
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		run := n.Execution
		if err := lockWorkflow(ctx, tx, lockLiveWorkflowSQL, run.ProjectID, run.WorkflowID); err != nil {
			return err
		}
		if run.IdempotencyKey != "" {
			existing, err := scanExecution(tx.QueryRowContext(ctx, findExecutionByKeySQL, run.ProjectID, run.WorkflowID, run.IdempotencyKey))
			if err == nil || !errors.Is(err, sql.ErrNoRows) {
				execution = existing
				return err
			}
		}
		state, err := admitExecution(ctx, tx, run, admit)
		if err != nil {
			return err
		}
		execution, err = insertExecution(ctx, tx, run, state, n.Tasks)
		created = err == nil
		return err
	})
	switch {
	case errors.Is(err, model.ErrNotFound), errors.Is(err, model.ErrConcurrencyLimit):
		return model.Execution{}, false, err
	case err != nil:
		return model.Execution{}, false, fmt.Errorf("start workflow execution: %w", err)
	}
	return execution, created, nil
}

func lockWorkflow(ctx context.Context, tx *sql.Tx, query, projectID, workflowID string) error {
	var id string
	err := tx.QueryRowContext(ctx, query, projectID, workflowID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return model.ErrNotFound
	}
	return err
}

func activeExecutions(ctx context.Context, tx *sql.Tx, projectID, workflowID string) ([]model.ActiveExecution, error) {
	return queryAll(ctx, tx, func(row rowScanner) (model.ActiveExecution, error) {
		var a model.ActiveExecution
		err := row.Scan(&a.ID, &a.State, &a.CreatedAt)
		return a, err
	}, activeExecutionsSQL, projectID, workflowID)
}

// admitExecution asks admit which state the new run starts in.
func admitExecution(ctx context.Context, tx *sql.Tx, run model.Execution, admit func([]model.ActiveExecution) model.Admission) (model.ExecutionState, error) {
	active, err := activeExecutions(ctx, tx, run.ProjectID, run.WorkflowID)
	if err != nil {
		return "", err
	}
	admission := admit(active)
	switch {
	case admission.Reject:
		return "", model.ErrConcurrencyLimit
	case admission.Queue:
		return model.ExecutionQueued, nil
	default:
		return model.ExecutionRunning, nil
	}
}

func insertExecution(ctx context.Context, tx *sql.Tx, run model.Execution, state model.ExecutionState, tasks []model.TaskRun) (model.Execution, error) {
	inserted, err := scanExecution(tx.QueryRowContext(ctx, insertExecutionSQL, run.ID, run.ProjectID, run.WorkflowID, run.Revision,
		string(state), run.TriggerKind, run.TriggerKey, jsonObject(run.TriggerPayload), jsonObject(run.Inputs),
		run.IdempotencyKey, run.DeadlineAt, run.StartedBy))
	if err != nil {
		return model.Execution{}, err
	}
	actor := run.StartedBy
	if actor == "" {
		actor = model.ActorSystem
	}
	if err := writeHistory(ctx, tx, run.ProjectID, run.ID, model.HistoryEntry{To: string(state), Actor: actor}); err != nil {
		return model.Execution{}, err
	}
	for position, task := range tasks {
		if _, err := tx.ExecContext(ctx, insertTaskRunSQL, task.ID, run.ProjectID, run.ID, task.Key, task.Type, task.ErrorHandler,
			task.Iteration, position, string(task.State), task.MaxAttempts, task.TimeoutSeconds, task.AllowFailure); err != nil {
			return model.Execution{}, err
		}
		entry := model.HistoryEntry{TaskRunID: task.ID, To: string(task.State), Actor: actor}
		if err := writeHistory(ctx, tx, run.ProjectID, run.ID, entry); err != nil {
			return model.Execution{}, err
		}
	}
	return inserted, nil
}

func writeHistory(ctx context.Context, tx *sql.Tx, projectID, executionID string, e model.HistoryEntry) error {
	_, err := tx.ExecContext(ctx, insertWorkflowHistorySQL, projectID, executionID, e.TaskRunID, e.AttemptNo, e.From, e.To, e.Reason, e.Actor)
	return err
}

// PromoteQueued starts the queued runs pick chooses among the workflow's unfinished ones.
func (s *Store) PromoteQueued(ctx context.Context, projectID, workflowID string, pick func([]model.ActiveExecution) []string) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := lockWorkflow(ctx, tx, lockWorkflowSQL, projectID, workflowID); err != nil {
			return err
		}
		active, err := activeExecutions(ctx, tx, projectID, workflowID)
		if err != nil {
			return err
		}
		for _, id := range pick(active) {
			if err := promoteExecution(ctx, tx, projectID, workflowID, id); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, model.ErrNotFound) {
		return err
	}
	if err != nil {
		return fmt.Errorf("promote workflow executions: %w", err)
	}
	return nil
}

func promoteExecution(ctx context.Context, tx *sql.Tx, projectID, workflowID, id string) error {
	result, err := tx.ExecContext(ctx, promoteExecutionSQL, projectID, workflowID, id)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	return writeHistory(ctx, tx, projectID, id, model.HistoryEntry{
		From: string(model.ExecutionQueued), To: string(model.ExecutionRunning), Actor: model.ActorSystem,
	})
}

func scanExecution(row rowScanner) (model.Execution, error) {
	var e model.Execution
	var payload, inputs []byte
	err := row.Scan(&e.ID, &e.ProjectID, &e.WorkflowID, &e.Revision, &e.State, &e.TriggerKind, &e.TriggerKey, &payload, &inputs,
		&e.IdempotencyKey, &e.DeadlineAt, &e.StartedBy, &e.ErrorSummary, &e.CreatedAt, &e.StartedAt, &e.EndedAt)
	e.TriggerPayload, e.Inputs = payload, inputs
	return e, err
}

func scanTaskRun(row rowScanner) (model.TaskRun, error) {
	var t model.TaskRun
	var outputs []byte
	err := row.Scan(&t.ID, &t.ProjectID, &t.ExecutionID, &t.Key, &t.Type, &t.ErrorHandler, &t.Iteration, &t.State, &t.Reason,
		&t.Attempts, &t.MaxAttempts, &t.TimeoutSeconds, &t.AllowFailure, &t.AvailableAt, &t.LeaseToken, &t.LeaseExpiresAt,
		&outputs, &t.Error, &t.CreatedAt, &t.StartedAt, &t.EndedAt)
	t.Outputs = outputs
	return t, err
}

// GetExecution returns one run of the project.
func (s *Store) GetExecution(ctx context.Context, projectID, executionID string) (model.Execution, error) {
	execution, err := scanExecution(s.db.QueryRowContext(ctx, getExecutionSQL, projectID, executionID))
	if err != nil {
		return model.Execution{}, workflowError("get workflow execution", err)
	}
	return execution, nil
}

// ListExecutions returns the project's runs, newest first.
func (s *Store) ListExecutions(ctx context.Context, projectID string, f model.ExecutionFilter) ([]model.Execution, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = defaultWorkflowListLimit
	}
	executions, err := queryAll(ctx, s.db, scanExecution, listExecutionsSQL, projectID, f.WorkflowID, string(f.State),
		f.TriggerKind, unsetAsNil(f.Since), unsetAsNil(f.Until), min(limit, maxWorkflowListLimit))
	if err != nil {
		return nil, fmt.Errorf("list workflow executions: %w", err)
	}
	return executions, nil
}

func unsetAsNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// requireOwned answers model.ErrNotFound unless the query finds the parent in the project.
func (s *Store) requireOwned(ctx context.Context, query, projectID, id string) error {
	var found bool
	if err := s.db.QueryRowContext(ctx, query, projectID, id).Scan(&found); err != nil {
		return fmt.Errorf("find workflow record: %w", err)
	}
	if !found {
		return model.ErrNotFound
	}
	return nil
}

// ListTaskRuns returns a run's tasks in definition order.
func (s *Store) ListTaskRuns(ctx context.Context, projectID, executionID string) ([]model.TaskRun, error) {
	if err := s.requireOwned(ctx, workflowExecutionExistsSQL, projectID, executionID); err != nil {
		return nil, err
	}
	tasks, err := queryAll(ctx, s.db, scanTaskRun, listTaskRunsSQL, projectID, executionID)
	if err != nil {
		return nil, fmt.Errorf("list workflow task runs: %w", err)
	}
	return tasks, nil
}

// ListAttempts returns a task's tries, first first.
func (s *Store) ListAttempts(ctx context.Context, projectID, taskRunID string) ([]model.Attempt, error) {
	return s.listAttempts(ctx, workflowTaskRunExistsSQL, listAttemptsSQL, projectID, taskRunID)
}

// ListExecutionAttempts returns the tries of every task of a run.
func (s *Store) ListExecutionAttempts(ctx context.Context, projectID, executionID string) ([]model.Attempt, error) {
	return s.listAttempts(ctx, workflowExecutionExistsSQL, listExecutionAttemptsSQL, projectID, executionID)
}

func (s *Store) listAttempts(ctx context.Context, ownedQuery, query, projectID, parentID string) ([]model.Attempt, error) {
	if err := s.requireOwned(ctx, ownedQuery, projectID, parentID); err != nil {
		return nil, err
	}
	attempts, err := queryAll(ctx, s.db, func(row rowScanner) (model.Attempt, error) {
		var a model.Attempt
		err := row.Scan(&a.TaskRunID, &a.Number, &a.State, &a.Error, &a.LogTail, &a.StartedAt, &a.EndedAt)
		return a, err
	}, query, projectID, parentID)
	if err != nil {
		return nil, fmt.Errorf("list workflow attempts: %w", err)
	}
	return attempts, nil
}

// ListHistory returns a run's state changes, oldest first.
func (s *Store) ListHistory(ctx context.Context, projectID, executionID string) ([]model.HistoryEntry, error) {
	if err := s.requireOwned(ctx, workflowExecutionExistsSQL, projectID, executionID); err != nil {
		return nil, err
	}
	history, err := queryAll(ctx, s.db, func(row rowScanner) (model.HistoryEntry, error) {
		var e model.HistoryEntry
		err := row.Scan(&e.ID, &e.TaskRunID, &e.AttemptNo, &e.From, &e.To, &e.Reason, &e.Actor, &e.At)
		return e, err
	}, listWorkflowHistorySQL, projectID, executionID)
	if err != nil {
		return nil, fmt.Errorf("list workflow history: %w", err)
	}
	return history, nil
}

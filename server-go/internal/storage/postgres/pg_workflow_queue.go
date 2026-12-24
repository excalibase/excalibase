package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

const (
	// The claim takes only task rows and never waits, so it cannot deadlock
	// with a decision that holds its run and tasks.
	claimCandidatesSQL   = `SELECT id, project_id, execution_id, task_key, task_type, is_error_handler, iteration_index, state, state_reason, attempt_count, max_attempts, timeout_seconds, allow_failure, available_at, COALESCE(lease_token, ''), lease_expires_at, outputs, error_message, created_at, started_at, ended_at FROM workflow_task_runs WHERE id IN (SELECT id FROM (SELECT t.id, row_number() OVER (PARTITION BY t.project_id ORDER BY t.available_at, t.id) AS place FROM workflow_task_runs t JOIN workflow_executions e ON e.project_id = t.project_id AND e.id = t.execution_id WHERE t.state = 'QUEUED' AND t.available_at <= $1 AND e.state = 'RUNNING' AND NOT (t.project_id = ANY($3))) ranked WHERE place <= $2) AND state = 'QUEUED' AND available_at <= $1 ORDER BY available_at, id LIMIT $4 FOR NO KEY UPDATE SKIP LOCKED`
	claimTaskRunSQL      = `UPDATE workflow_task_runs SET state = 'RUNNING', state_reason = '', attempt_count = attempt_count + 1, lease_token = $3, lease_expires_at = $4, started_at = COALESCE(started_at, $5) WHERE project_id = $1 AND id = $2 RETURNING id, project_id, execution_id, task_key, task_type, is_error_handler, iteration_index, state, state_reason, attempt_count, max_attempts, timeout_seconds, allow_failure, available_at, COALESCE(lease_token, ''), lease_expires_at, outputs, error_message, created_at, started_at, ended_at`
	openAttemptSQL       = `INSERT INTO workflow_attempts (project_id, task_run_id, attempt_no, state, started_at) VALUES ($1, $2, $3, 'RUNNING', $4)`
	heartbeatSQL         = `UPDATE workflow_task_runs SET lease_expires_at = NOW() + make_interval(secs => $4) WHERE project_id = $1 AND id = $2 AND lease_token = $3 AND state = 'RUNNING'`
	expiredLeasesSQL     = `SELECT project_id, execution_id, id FROM workflow_task_runs WHERE state = 'RUNNING' AND lease_expires_at < $1 ORDER BY lease_expires_at LIMIT $2`
	overdueExecutionsSQL = `SELECT project_id, workflow_id, id FROM workflow_executions WHERE deadline_at IS NOT NULL AND deadline_at <= $1 AND ended_at IS NULL ORDER BY deadline_at LIMIT $2`
	queuedWorkflowsSQL   = `SELECT project_id, workflow_id, (array_agg(id ORDER BY created_at, id))[1] FROM workflow_executions WHERE state = 'QUEUED' GROUP BY project_id, workflow_id ORDER BY min(created_at) LIMIT $1`
)

// ClaimTasks leases due tasks of running executions, at most PerProject from
// each project. It is the only workflow query that reads across projects.
func (s *Store) ClaimTasks(ctx context.Context, r model.ClaimRequest) ([]model.Claim, error) {
	var claims []model.Claim
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		skip := r.SkipProjects
		if skip == nil {
			skip = []string{}
		}
		due, err := queryAll(ctx, tx, scanTaskRun, claimCandidatesSQL, r.Now, r.PerProject, pq.Array(skip), r.Limit)
		if err != nil {
			return err
		}
		for _, task := range due {
			claim, err := claimTask(ctx, tx, task, r)
			if err != nil {
				return err
			}
			claims = append(claims, claim)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("claim workflow tasks: %w", err)
	}
	return claims, nil
}

func claimTask(ctx context.Context, tx *sql.Tx, due model.TaskRun, r model.ClaimRequest) (model.Claim, error) {
	token, err := uuid.NewRandom()
	if err != nil {
		return model.Claim{}, err
	}
	task, err := scanTaskRun(tx.QueryRowContext(ctx, claimTaskRunSQL, due.ProjectID, due.ID, token.String(), r.Now.Add(r.Lease), r.Now))
	if err != nil {
		return model.Claim{}, err
	}
	if _, err := tx.ExecContext(ctx, openAttemptSQL, task.ProjectID, task.ID, task.Attempts, r.Now); err != nil {
		return model.Claim{}, err
	}
	err = writeHistory(ctx, tx, task.ProjectID, task.ExecutionID, model.HistoryEntry{
		TaskRunID: task.ID, AttemptNo: task.Attempts, From: string(due.State), To: string(task.State), Actor: model.ActorSystem,
	})
	return model.Claim{Task: task, PriorReason: due.Reason}, err
}

// Heartbeat extends a lease that is still held.
func (s *Store) Heartbeat(ctx context.Context, projectID, taskRunID, leaseToken string, lease time.Duration) error {
	result, err := s.db.ExecContext(ctx, heartbeatSQL, projectID, taskRunID, leaseToken, lease.Seconds())
	if err != nil {
		return fmt.Errorf("heartbeat workflow task: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("heartbeat workflow task: %w", err)
	}
	if changed == 0 {
		return model.ErrLeaseLost
	}
	return nil
}

// ExpiredLeases lists running tasks whose lease ran out before now.
func (s *Store) ExpiredLeases(ctx context.Context, now time.Time, limit int) ([]model.TaskRef, error) {
	refs, err := queryAll(ctx, s.db, func(row rowScanner) (model.TaskRef, error) {
		var ref model.TaskRef
		err := row.Scan(&ref.ProjectID, &ref.ExecutionID, &ref.TaskRunID)
		return ref, err
	}, expiredLeasesSQL, now, limit)
	if err != nil {
		return nil, fmt.Errorf("list expired workflow leases: %w", err)
	}
	return refs, nil
}

func scanExecutionRef(row rowScanner) (model.ExecutionRef, error) {
	var ref model.ExecutionRef
	err := row.Scan(&ref.ProjectID, &ref.WorkflowID, &ref.ID)
	return ref, err
}

// OverdueExecutions lists unfinished runs past their deadline.
func (s *Store) OverdueExecutions(ctx context.Context, now time.Time, limit int) ([]model.ExecutionRef, error) {
	refs, err := queryAll(ctx, s.db, scanExecutionRef, overdueExecutionsSQL, now, limit)
	if err != nil {
		return nil, fmt.Errorf("list overdue workflow executions: %w", err)
	}
	return refs, nil
}

// QueuedWorkflows lists workflows with a queued run, the longest waiting first.
func (s *Store) QueuedWorkflows(ctx context.Context, limit int) ([]model.ExecutionRef, error) {
	refs, err := queryAll(ctx, s.db, scanExecutionRef, queuedWorkflowsSQL, limit)
	if err != nil {
		return nil, fmt.Errorf("list queued workflows: %w", err)
	}
	return refs, nil
}

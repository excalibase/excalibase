package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// takenBack is true for a row of due_work whose project got another state after the job last said its word. The trigger of
// state_since fires for every writer, also for an older server that knows no job.
const takenBack = `EXISTS (SELECT 1 FROM database_instances i WHERE i.project_id = due_work.project_id AND i.state_since > due_work.said_at)`

// stillWanted locks the job, then its project, and refuses when somebody else wrote the project's state since. Whoever wants
// to write it now waits until this transaction ends, and is then newer than the job.
func stillWanted(ctx context.Context, tx *sql.Tx, job storage.RouteJob) error {
	var wanted bool
	err := tx.QueryRowContext(ctx, `WITH job AS MATERIALIZED (SELECT project_id, said_at FROM due_work
			WHERE kind = 'project' AND project_id = $1 AND lease_owner = $2 FOR UPDATE)
		SELECT i.state_since <= job.said_at FROM job JOIN database_instances i USING (project_id) FOR NO KEY UPDATE OF i`, job.ProjectID, job.Owner).Scan(&wanted)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil // no longer this holder's job, which the write itself finds out
	case err != nil:
		return fmt.Errorf("is the job still wanted: %w", err)
	case !wanted:
		return storage.ErrTakenBack
	}
	return nil
}

// lockWanted is how a save and an end begin.
func lockWanted(ctx context.Context, tx *sql.Tx, job storage.RouteJob) error {
	if err := lockJob(ctx, tx, job.ProjectID); err != nil {
		return err
	}
	return stillWanted(ctx, tx, job)
}

// saidAgain lets the job's own write of the project's state count as its word.
func saidAgain(ctx context.Context, tx *sql.Tx, projectID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE due_work SET said_at = GREATEST(said_at, (SELECT state_since FROM database_instances WHERE project_id = $1))
		WHERE kind = 'project' AND project_id = $1`, projectID)
	return err
}

// TakenBack is asked when a server holds the project's lease and before it does anything.
func (s *Store) TakenBack(ctx context.Context, job storage.RouteJob) (bool, error) {
	err := s.inTx(ctx, func(tx *sql.Tx) error { return stillWanted(ctx, tx, job) })
	if errors.Is(err, storage.ErrTakenBack) {
		return true, nil
	}
	return false, err
}

const endTakenBackSQL = `WITH ended AS (DELETE FROM due_work WHERE kind = 'project' AND NOT on_hold AND COALESCE(lease_expires_at < clock_timestamp(), TRUE)
			AND EXISTS (SELECT 1 FROM database_instances i WHERE i.project_id = due_work.project_id AND i.state_since > due_work.said_at) RETURNING project_id, route, done, undoing)
		INSERT INTO audit_log (action, resource, resource_id, project_id, details, timestamp)
		SELECT $1, 'project', project_id, project_id, jsonb_build_object('route', route, 'done', done, 'undoing', undoing)::text, clock_timestamp() FROM ended`

// EndTakenBack removes the jobs nobody wants any more, with what they had done in the audit log. It undoes nothing: the
// customer goes on with what is there. A job a server holds, or staff hold, is left for later.
func (s *Store) EndTakenBack(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, endTakenBackSQL, storage.AuditTakenBack)
	if err != nil {
		return fmt.Errorf("end the jobs taken back: %w", err)
	}
	return nil
}

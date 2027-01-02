package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// queuePage is how many jobs the staff's page shows; the counts are over all of them.
const queuePage = 200

// queueJobs is the page: the oldest jobs first. It holds takenBack word for word.
const queueJobs = `SELECT project_id, org_id, route, steps, done, undoing, on_hold, COALESCE(lease_expires_at > clock_timestamp(), FALSE), EXISTS (SELECT 1 FROM database_instances i WHERE i.project_id = due_work.project_id AND i.state_since > due_work.said_at),
				attempts, failures, last_error, begun_at, moved_at, due_at
			FROM due_work WHERE kind = 'project' ORDER BY begun_at, project_id LIMIT $1`

// RouteQueue is what staff see: the oldest open jobs, and what waits for their answer while the queue is stopped.
func (s *Store) RouteQueue(ctx context.Context) (q storage.Queue, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SET TRANSACTION ISOLATION LEVEL REPEATABLE READ`); err != nil {
			return err
		}
		if q.Before, err = beforeTheStop(ctx, tx); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT stopped_at FROM route_noted), (SELECT count(*) FROM due_work WHERE kind = 'project')`).Scan(&q.StoppedAt, &q.Open); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, queueJobs, queuePage)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var j storage.QueueJob
			if err := rows.Scan(&j.ProjectID, &j.OrgID, &j.Route, pq.Array(&j.Steps), pq.Array(&j.Done), &j.Undoing, &j.OnHold, &j.Running, &j.TakenBack,
				&j.Deaths, &j.Failures, &j.LastError, &j.BegunAt, &j.MovedAt, &j.DueAt); err != nil {
				return err
			}
			q.Jobs = append(q.Jobs, j)
		}
		return rows.Err()
	})
	if err != nil {
		return storage.Queue{}, fmt.Errorf("read the queue: %w", err)
	}
	return q, nil
}

// beforeTheStop counts what waits for staff. Clicks made since the stop go on meanwhile, so they do not count: staff could
// otherwise never say yes to what they see.
func beforeTheStop(ctx context.Context, tx *sql.Tx) (b storage.QueueBefore, err error) {
	err = tx.QueryRowContext(ctx, `SELECT count(*), COALESCE(max(number), 0), count(*) FILTER (WHERE on_hold) FROM due_work
		WHERE kind = 'project' AND begun_at <= (SELECT stopped_at FROM route_noted)`).Scan(&b.Jobs, &b.Highest, &b.OnHold)
	return b, err
}

// AcceptRoutes lets the queue go on when what waits is still what staff have seen. False: it changed, or nothing is stopped.
func (s *Store) AcceptRoutes(ctx context.Context, seen storage.QueueBefore) (accepted bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, lockClaims); err != nil {
			return err
		}
		var stopped bool
		if err := tx.QueryRowContext(ctx, `SELECT stopped_at IS NOT NULL FROM route_noted`).Scan(&stopped); err != nil || !stopped {
			return err
		}
		if now, err := beforeTheStop(ctx, tx); err != nil || now != seen {
			return err
		}
		accepted = true
		return acceptTx(ctx, tx)
	})
	return accepted && err == nil, err
}

// HoldRoute keeps every server away from the project's job until staff let it go. The job loses its server's name in the same
// write, also one whose lease ran out, so that server can save nothing more; what it has begun outside may still end, which
// running says.
func (s *Store) HoldRoute(ctx context.Context, projectID string) (found, running bool, err error) {
	err = s.db.QueryRowContext(ctx, `WITH job AS (SELECT project_id, COALESCE(lease_expires_at > clock_timestamp(), FALSE) AS alive FROM due_work
			WHERE kind = 'project' AND project_id = $1 FOR UPDATE)
		UPDATE due_work d SET on_hold = TRUE, updated_at = CASE WHEN on_hold THEN updated_at ELSE clock_timestamp() END, attempts = CASE WHEN alive THEN GREATEST(attempts - 1, 0) ELSE attempts END,
			lease_owner = NULL, lease_expires_at = NULL
		FROM job WHERE d.kind = 'project' AND d.project_id = job.project_id RETURNING alive`, projectID).Scan(&running)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	return err == nil, running, err
}

// StartRoute lets a held job go, or sends one that rests after failures or deaths on its way now. A wait on purpose (the days
// before a delete) stays as it is.
func (s *Store) StartRoute(ctx context.Context, projectID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE due_work SET on_hold = FALSE,
			due_at = CASE WHEN moved_at > clock_timestamp() THEN due_at ELSE LEAST(due_at, clock_timestamp()) END,
			attempts = CASE WHEN lease_expires_at > clock_timestamp() THEN attempts ELSE 0 END
		WHERE kind = 'project' AND project_id = $1`, projectID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// QueueTroubles are the projects staff have to look at: no finished step, or held by staff, for longer than than, servers that died with the job,
// and, for a day, jobs that ended because the project was changed beside them.
func (s *Store) QueueTroubles(ctx context.Context, than time.Duration) ([]storage.QueueTrouble, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT project_id, CASE WHEN on_hold THEN 'held' ELSE 'stuck' END FROM due_work WHERE kind = 'project' AND CASE WHEN on_hold THEN updated_at ELSE moved_at END < clock_timestamp() - make_interval(secs => $1)
		UNION SELECT project_id, 'deaths' FROM due_work WHERE kind = 'project' AND attempts >= 3
		UNION SELECT project_id, 'taken_back' FROM audit_log WHERE timestamp > clock_timestamp() - interval '1 day' AND action = $2
		ORDER BY 1, 2`, than.Seconds(), storage.AuditTakenBack)
	if err != nil {
		return nil, fmt.Errorf("read the queue's troubles: %w", err)
	}
	defer rows.Close()
	var troubles []storage.QueueTrouble
	for rows.Next() {
		var t storage.QueueTrouble
		if err := rows.Scan(&t.ProjectID, &t.What); err != nil {
			return nil, err
		}
		troubles = append(troubles, t)
	}
	return troubles, rows.Err()
}

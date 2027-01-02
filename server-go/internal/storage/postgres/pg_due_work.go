package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.DueWorkStore = (*Store)(nil)

// NotifyDueWork moves the row sooner, never into the past. While a replica holds
// the row its due time is left alone and the announcement is remembered in
// wake_due, which the holder's completion honours, so work that arrives during a
// run is not pushed back by the run's own, older, idea of what is next. Writes
// nothing when the row is already due at or before the announced time.
func (s *Store) NotifyDueWork(ctx context.Context, kind, projectID string, due, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO due_work (kind, project_id, due_at, updated_at)
		VALUES ($1, $2, GREATEST($3::timestamptz, $4::timestamptz), $4)
		ON CONFLICT (kind, project_id) DO UPDATE SET
			due_at = CASE WHEN due_work.lease_owner IS NOT NULL
			              THEN due_work.due_at ELSE LEAST(due_work.due_at, EXCLUDED.due_at) END,
			wake_due = CASE WHEN due_work.lease_owner IS NOT NULL
			                THEN LEAST(COALESCE(due_work.wake_due, EXCLUDED.due_at), EXCLUDED.due_at)
			                ELSE due_work.wake_due END,
			updated_at = $4
		WHERE (due_work.lease_owner IS NOT NULL
		       AND (due_work.wake_due IS NULL OR due_work.wake_due > EXCLUDED.due_at))
		   OR (due_work.lease_owner IS NULL AND due_work.due_at > EXCLUDED.due_at)`,
		kind, projectID, due, now)
	if err != nil {
		return fmt.Errorf("notify due work: %w", err)
	}
	return nil
}

// SeedDueWork creates the row when absent.
func (s *Store) SeedDueWork(ctx context.Context, kind, projectID string, due, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO due_work (kind, project_id, due_at, updated_at)
		VALUES ($1, $2, GREATEST($3::timestamptz, $4::timestamptz), $4)
		ON CONFLICT (kind, project_id) DO NOTHING`, kind, projectID, due, now)
	if err != nil {
		return fmt.Errorf("seed due work: %w", err)
	}
	return nil
}

// ClaimDueWork leases the rows due at now. SKIP LOCKED keeps concurrent claimers on different rows; the lease condition
// lets another replica take over a row whose holder stopped. It is one transaction, so a claim whose answer is lost is
// never sent twice, and what it may have taken is given back at once by its own name: nobody else knows of it.
func (s *Store) ClaimDueWork(ctx context.Context, owner string, now time.Time, lease time.Duration, limit int, kinds []string) ([]storage.DueWork, error) {
	claimed, err := s.claimDueWork(ctx, owner, now, lease, limit, kinds)
	if err == nil {
		return claimed, nil
	}
	freeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	// When this fails too, the rows wait until their lease ends, as those of a dead server do. Only the kinds asked for: another
	// loop of this server may hold a row of its own kind under the same name.
	_, freeErr := s.db.ExecContext(freeCtx, `UPDATE due_work SET lease_owner = NULL, lease_expires_at = NULL, attempts = GREATEST(attempts - 1, 0)
		WHERE lease_owner = $1 AND ($2::text[] IS NULL OR kind = ANY($2))`, owner, kindFilter(kinds))
	return nil, fmt.Errorf("claim due work: %w", errors.Join(err, freeErr))
}

func (s *Store) claimDueWork(ctx context.Context, owner string, now time.Time, lease time.Duration, limit int, kinds []string) ([]storage.DueWork, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// A server that stands still before the commit would keep its rows locked, and a change to one of them waiting.
	if _, err := tx.ExecContext(ctx, `SET LOCAL idle_in_transaction_session_timeout = '10s'`); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
		UPDATE due_work SET lease_owner = $1, lease_expires_at = $2, attempts = attempts + 1, wake_due = NULL, rearm_due = NULL, updated_at = $3
		WHERE (kind, project_id) IN (
			SELECT kind, project_id FROM due_work
			WHERE due_at <= $3 AND (lease_expires_at IS NULL OR lease_expires_at <= $3)
			  AND ($5::text[] IS NULL OR kind = ANY($5))
			ORDER BY due_at LIMIT $4 FOR UPDATE SKIP LOCKED)
		RETURNING kind, project_id, due_at, attempts`,
		owner, now.Add(lease), now, limit, kindFilter(kinds))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claimed []storage.DueWork
	for rows.Next() {
		w := storage.DueWork{Owner: owner}
		if err := rows.Scan(&w.Kind, &w.ProjectID, &w.DueAt, &w.Attempts); err != nil {
			return nil, fmt.Errorf("scan due work: %w", err)
		}
		claimed = append(claimed, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return claimed, nil
}

// kindFilter is nil (no filter) or the kinds as an array argument.
func kindFilter(kinds []string) any {
	if kinds == nil {
		return nil
	}
	return pq.Array(kinds)
}

const armDueWorkSQL = `
		INSERT INTO due_work (kind, project_id, due_at, updated_at)
		VALUES ($1, $2, GREATEST($3::timestamptz, $4::timestamptz), $4)
		ON CONFLICT (kind, project_id) DO UPDATE SET
			due_at = CASE WHEN (due_work.lease_owner IS NOT NULL AND due_work.lease_expires_at > $4) THEN due_work.due_at ELSE EXCLUDED.due_at END,
			rearm_due = CASE WHEN (due_work.lease_owner IS NOT NULL AND due_work.lease_expires_at > $4) THEN EXCLUDED.due_at ELSE NULL END,
			wake_due = CASE WHEN (due_work.lease_owner IS NOT NULL AND due_work.lease_expires_at > $4) THEN due_work.wake_due ELSE NULL END,
			lease_owner = CASE WHEN (due_work.lease_owner IS NOT NULL AND due_work.lease_expires_at > $4) THEN due_work.lease_owner ELSE NULL END,
			lease_expires_at = CASE WHEN (due_work.lease_owner IS NOT NULL AND due_work.lease_expires_at > $4) THEN due_work.lease_expires_at ELSE NULL END,
			attempts = CASE WHEN (due_work.lease_owner IS NOT NULL AND due_work.lease_expires_at > $4) THEN due_work.attempts ELSE 0 END,
			last_error = CASE WHEN (due_work.lease_owner IS NOT NULL AND due_work.lease_expires_at > $4) THEN due_work.last_error ELSE '' END,
			updated_at = $4`

// ArmDueWork sets the row due at due and clears any announcement. A row a replica
// is running right now keeps its lease (taking it would skip that run's
// follow-up, a backup) and remembers the new time in rearm_due, which the
// holder's completion arms in place of the time it worked out before the change.
func (s *Store) ArmDueWork(ctx context.Context, kind, projectID string, due, now time.Time) error {
	_, err := s.db.ExecContext(ctx, armDueWorkSQL, kind, projectID, due, now)
	if err != nil {
		return fmt.Errorf("arm due work: %w", err)
	}
	return nil
}

// heldSQL is a row a replica is running with a live lease ($4 is now).
const heldSQL = `(due_work.lease_owner IS NOT NULL AND due_work.lease_expires_at > $4)`

// RemoveDueWork deletes the owner's row unless work was announced (wake_due) or the
// schedule was re-timed (rearm_due) during the run.
func (s *Store) RemoveDueWork(ctx context.Context, kind, projectID, owner string) (bool, error) {
	return s.ownedUpdate(ctx, `DELETE FROM due_work
		WHERE kind = $1 AND project_id = $2 AND lease_owner = $3 AND wake_due IS NULL AND rearm_due IS NULL`, kind, projectID, owner)
}

// ExtendDueWork renews the owner's lease.
func (s *Store) ExtendDueWork(ctx context.Context, kind, projectID, owner string, now time.Time, lease time.Duration) (bool, error) {
	return s.ownedUpdate(ctx, `UPDATE due_work SET lease_expires_at = $4, updated_at = $5
		WHERE kind = $1 AND project_id = $2 AND lease_owner = $3 AND lease_expires_at > $5`,
		kind, projectID, owner, now.Add(lease), now)
}

// CompleteDueWork re-arms the row at next and releases it. Work announced during the
// run (wake_due) keeps the row due at that time if it is sooner than next. A lease that expired is still the
// owner's until someone else claims it, which is what lease_owner checks.
func (s *Store) CompleteDueWork(ctx context.Context, kind, projectID, owner string, next, now time.Time) (bool, error) {
	return s.ownedUpdate(ctx, `UPDATE due_work SET
			due_at = COALESCE(rearm_due, LEAST(GREATEST($4::timestamptz, $5::timestamptz), COALESCE(wake_due, 'infinity'::timestamptz))),
			rearm_due = NULL, wake_due = NULL, lease_owner = NULL, lease_expires_at = NULL, attempts = 0, last_error = '', updated_at = $5
		WHERE kind = $1 AND project_id = $2 AND lease_owner = $3`,
		kind, projectID, owner, next, now)
}

// FailDueWork re-arms the row at retryAt with the error and releases it.
func (s *Store) FailDueWork(ctx context.Context, kind, projectID, owner string, retryAt, now time.Time, errText string) (bool, error) {
	return s.ownedUpdate(ctx, `UPDATE due_work SET
			due_at = COALESCE(rearm_due, LEAST(GREATEST($4::timestamptz, $5::timestamptz), COALESCE(wake_due, 'infinity'::timestamptz))),
			rearm_due = NULL, wake_due = NULL, lease_owner = NULL, lease_expires_at = NULL, last_error = $6, updated_at = $5
		WHERE kind = $1 AND project_id = $2 AND lease_owner = $3`,
		kind, projectID, owner, retryAt, now, errText)
}

// ReleaseDueWork gives the row back as if never claimed.
func (s *Store) ReleaseDueWork(ctx context.Context, kind, projectID, owner string) (bool, error) {
	return s.ownedUpdate(ctx, `UPDATE due_work SET lease_owner = NULL, lease_expires_at = NULL,
			attempts = GREATEST(attempts - 1, 0)
		WHERE kind = $1 AND project_id = $2 AND lease_owner = $3`, kind, projectID, owner)
}

// DeleteDueWork removes the row.
func (s *Store) DeleteDueWork(ctx context.Context, kind, projectID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM due_work WHERE kind = $1 AND project_id = $2`, kind, projectID); err != nil {
		return fmt.Errorf("delete due work: %w", err)
	}
	return nil
}

func (s *Store) ownedUpdate(ctx context.Context, query string, args ...any) (bool, error) {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("due work update: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ProjectsWithFunctions lists the projects that have a deployed function, from
// the platform's own records, so a backfill never has to open a tenant database.
func (s *Store) ProjectsWithFunctions(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT project_id FROM edge_functions ORDER BY project_id`)
	if err != nil {
		return nil, fmt.Errorf("list function projects: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan function project: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

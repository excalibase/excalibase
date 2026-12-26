package accountdelete

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// DefaultLease bounds one project's schedule, and one cancel's restore, before the sweep may take over. It
// must outlast the stop a schedule waits for (EXCALIBASE_PAUSE_TIMEOUT); SetLease sets it from that.
const DefaultLease = time.Hour

const (
	claimSchedulingSQL = `UPDATE account_deletions SET busy_until = now() + make_interval(secs => $2), busy_token = $3, busy_since = now() WHERE user_id = $1 AND status = 'pending' AND (busy_until IS NULL OR busy_until <= now()) RETURNING requested_at, queued_projects`
	// A project that is gone has no other owner; its status is read next.
	ownsProjectSQL    = `SELECT NOT EXISTS (SELECT 1 FROM database_instances d JOIN orgs o ON o.id = d.org_id WHERE d.project_id = $2 AND (o.owner_id <> $1 OR EXISTS (SELECT 1 FROM org_other_people(o.id, o.owner_id))))`
	queueProjectSQL   = `UPDATE account_deletions SET queued_projects = array_append(array_remove(queued_projects, $3), $3) WHERE user_id = $1 AND requested_at = $2 AND status = 'pending'`
	unqueueProjectSQL = `UPDATE account_deletions SET queued_projects = array_remove(queued_projects, $3) WHERE user_id = $1 AND requested_at = $2 AND status = 'pending'`
	// The release locks the account's row, so it orders with a cancel, a restore's end and a request.
	lockReleaseSQL = `SELECT status, requested_at = $2, COALESCE(busy_token = $3, false) FROM account_deletions WHERE user_id = $1 FOR UPDATE`
	// Only the lease's own token ends it; a restoring row keeps its restore lease. busy_since stays: the last
	// claim bounds the deletions a schedule of this deletion may still set, which a restore reads.
	endLeaseSQL = `UPDATE account_deletions SET busy_token = NULL, busy_until = CASE WHEN status = 'pending' THEN NULL ELSE busy_until END WHERE user_id = $1`
	// A project stopped once its deletion is no longer pending joins whatever the account's row is now: the
	// restore, which the sweep retries until it is back, or a later pending deletion, whose cancel restores it.
	// The due date the schedule set goes with it ($3, NULL when it set none), so a restore cancels that date only.
	handOnSQL = `UPDATE account_deletions SET queued_projects = array_append(array_remove(queued_projects, $2), $2), restore_due = CASE WHEN $3::timestamptz IS NULL THEN restore_due - $2::text ELSE restore_due || jsonb_build_object($2::text, $3::timestamptz) END WHERE user_id = $1 AND status IN ('restoring', 'pending')`
	// The schedule's own deletion keeps the due date it set, for a cancel's restore to match.
	recordQueuedDueSQL = `UPDATE account_deletions SET restore_due = CASE WHEN $3::timestamptz IS NULL THEN restore_due - $2::text ELSE restore_due || jsonb_build_object($2::text, $3::timestamptz) END WHERE user_id = $1`
	// With no row, or only an unfinished confirmation, a restore is opened for the project.
	openRestoreSQL = `INSERT INTO account_deletions (user_id, status, requested_by, requested_at, due_at, queued_projects, restored_at, restore_due, busy_until) VALUES ($1, 'restoring', 'self', $2, now(), ARRAY[$3], now(), CASE WHEN $4::timestamptz IS NULL THEN '{}'::jsonb ELSE jsonb_build_object($3::text, $4::timestamptz) END, now()) ON CONFLICT (user_id) DO UPDATE SET status = 'restoring', confirm_hash = NULL, queued_projects = EXCLUDED.queued_projects, restored_at = EXCLUDED.restored_at, restore_due = EXCLUDED.restore_due, busy_until = now() WHERE account_deletions.status = 'confirming'`
)

// SetLease replaces DefaultLease.
func (s *PostgresStore) SetLease(lease time.Duration) { s.lease = lease }

func (s *PostgresStore) leaseSeconds() float64 {
	if s.lease <= 0 {
		return DefaultLease.Seconds()
	}
	return s.lease.Seconds()
}

// ClaimScheduling leases the pending deletion in one statement; no connection is kept for the schedule.
func (s *PostgresStore) ClaimScheduling(ctx context.Context, userID string) (*SchedulingClaim, error) {
	token, _, err := mintToken()
	if err != nil {
		return nil, err
	}
	claim := &SchedulingClaim{UserID: userID, Token: token}
	err = s.db.QueryRowContext(ctx, claimSchedulingSQL, userID, s.leaseSeconds(), token).Scan(&claim.RequestedAt, pq.Array(&claim.Queued))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lease the deletion: %w", err)
	}
	return claim, nil
}

// OwnsProject says the project's organization is no other account's and nobody else uses it.
func (s *PostgresStore) OwnsProject(ctx context.Context, userID, projectID string) (bool, error) {
	var owns bool
	if err := s.db.QueryRowContext(ctx, ownsProjectSQL, userID, projectID).Scan(&owns); err != nil {
		return false, fmt.Errorf("read the project's owner: %w", err)
	}
	return owns, nil
}

// SetQueued adds the project to, or takes it off, the projects the deletion queued.
func (s *PostgresStore) SetQueued(ctx context.Context, claim *SchedulingClaim, projectID string, queued bool) error {
	query := unqueueProjectSQL
	if queued {
		query = queueProjectSQL
	}
	if _, err := s.db.ExecContext(ctx, query, claim.UserID, claim.RequestedAt, projectID); err != nil {
		return fmt.Errorf("record the queued project: %w", err)
	}
	return nil
}

// ReleaseScheduling ends the claim's own lease and reports whether its deletion is still pending. When it is
// not, the project the schedule queued (if any) joins the account's row as it is now, read under its lock: the
// restore, a later pending deletion, or a restore opened for it. No project a cancel must bring back is dropped.
// The due date the schedule set goes with the project wherever it lands.
func (s *PostgresStore) ReleaseScheduling(ctx context.Context, claim *SchedulingClaim, queued Queued) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin release: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	pending, err := releaseLocked(ctx, tx, claim, queued)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit release: %w", err)
	}
	return pending, nil
}

func releaseLocked(ctx context.Context, tx *sql.Tx, claim *SchedulingClaim, queued Queued) (bool, error) {
	var status string
	var same, mine bool
	due := dueArg(queued.DueAt)
	err := tx.QueryRowContext(ctx, lockReleaseSQL, claim.UserID, claim.RequestedAt, claim.Token).Scan(&status, &same, &mine)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, handOff(ctx, tx, queued.ProjectID, openRestoreSQL, claim.UserID, claim.RequestedAt, queued.ProjectID, due)
	case err != nil:
		return false, fmt.Errorf("lock the deletion: %w", err)
	}
	if mine {
		if _, err := tx.ExecContext(ctx, endLeaseSQL, claim.UserID); err != nil {
			return false, fmt.Errorf("end the lease: %w", err)
		}
	}
	// The claim's own deletion is still pending: what it queued is already on it, the due date not yet.
	if same && status == statusPending {
		return true, handOff(ctx, tx, queued.ProjectID, recordQueuedDueSQL, claim.UserID, queued.ProjectID, due)
	}
	if status == statusConfirming {
		return false, handOff(ctx, tx, queued.ProjectID, openRestoreSQL, claim.UserID, claim.RequestedAt, queued.ProjectID, due)
	}
	return false, handOff(ctx, tx, queued.ProjectID, handOnSQL, claim.UserID, queued.ProjectID, due)
}

// dueArg is the due date as a query argument: NULL when the schedule set none.
func dueArg(due *time.Time) any {
	if due == nil {
		return nil
	}
	return due.UTC()
}

// handOff gives the restore a project the schedule queued; there is nothing to give when it queued none.
func handOff(ctx context.Context, tx *sql.Tx, projectID, query string, args ...any) error {
	if projectID == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("hand the project to the restore: %w", err)
	}
	return nil
}

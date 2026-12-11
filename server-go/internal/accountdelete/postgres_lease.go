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
	claimSchedulingSQL = `UPDATE account_deletions SET busy_until = now() + make_interval(secs => $2) WHERE user_id = $1 AND status = 'pending' AND (busy_until IS NULL OR busy_until <= now()) RETURNING requested_at, queued_projects`
	queueProjectSQL    = `UPDATE account_deletions SET queued_projects = array_append(array_remove(queued_projects, $3), $3) WHERE user_id = $1 AND requested_at = $2 AND status = 'pending'`
	unqueueProjectSQL  = `UPDATE account_deletions SET queued_projects = array_remove(queued_projects, $3) WHERE user_id = $1 AND requested_at = $2 AND status = 'pending'`
	// Pending is also a later request's deletion: what the schedule queued is that deletion's to delete.
	releaseSchedulingSQL = `WITH released AS (UPDATE account_deletions SET busy_until = NULL WHERE user_id = $1 AND requested_at = $2 AND status = 'pending' RETURNING 1) SELECT EXISTS (SELECT 1 FROM released) OR EXISTS (SELECT 1 FROM account_deletions WHERE user_id = $1 AND status = 'pending')`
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
	claim := &SchedulingClaim{UserID: userID}
	err := s.db.QueryRowContext(ctx, claimSchedulingSQL, userID, s.leaseSeconds()).Scan(&claim.RequestedAt, pq.Array(&claim.Queued))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lease the deletion: %w", err)
	}
	return claim, nil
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

// ReleaseScheduling ends the claim's lease; pending is false when no deletion of the account is pending now.
func (s *PostgresStore) ReleaseScheduling(ctx context.Context, claim *SchedulingClaim) (bool, error) {
	var pending bool
	if err := s.db.QueryRowContext(ctx, releaseSchedulingSQL, claim.UserID, claim.RequestedAt).Scan(&pending); err != nil {
		return false, fmt.Errorf("end the lease: %w", err)
	}
	return pending, nil
}

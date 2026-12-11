package accountdelete

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

const (
	// The claims below are short; a cancel waits this long for one, then answers busy with its token unspent.
	cancelLockTimeoutSQL = `SET LOCAL lock_timeout = '5s'`
	// busy is whether a project of the deletion is being scheduled under an unexpired lease.
	cancelClaimSQL = `SELECT d.user_id, d.queued_projects, EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = d.user_id), COALESCE(d.busy_until > now(), false) FROM account_deletions d WHERE d.cancel_hash = $1 AND d.status = 'pending' AND d.due_at > $2 FOR UPDATE OF d`
	switchOnSQL    = `UPDATE users SET active = true, updated_at = $2 WHERE id = $1 RETURNING email`
	// The token is spent and the row kept, restoring, under a lease, until the projects are back.
	startRestoreSQL  = `UPDATE account_deletions SET status = 'restoring', cancel_hash = NULL, busy_until = now() + make_interval(secs => $2) WHERE user_id = $1`
	finishRestoreSQL = `DELETE FROM account_deletions WHERE user_id = $1 AND status = 'restoring'`
	// The lease ends now, so the sweep's next pass retries what did not come back.
	keepRestoringSQL = `UPDATE account_deletions SET queued_projects = $2, busy_until = now() WHERE user_id = $1 AND status = 'restoring'`
	staleRestoresSQL = `UPDATE account_deletions SET busy_until = now() + make_interval(secs => $1) WHERE status = 'restoring' AND (busy_until IS NULL OR busy_until <= now()) RETURNING user_id, queued_projects`
	pendingListSQL   = `SELECT user_id, requested_by, due_at, scheduled_projects FROM account_deletions WHERE status = 'pending' ORDER BY due_at, user_id`
	purgeClaimSQL    = `SELECT d.due_at, u.email FROM account_deletions d JOIN users u ON u.id = d.user_id WHERE d.user_id = $1 AND d.status = 'pending' FOR UPDATE`
	// The lock project creation and the org delete take (pg_orgs.go), so no project lands in an org being deleted.
	orgSlotLockSQL = `SELECT pg_advisory_xact_lock(421, hashtext($1))`
	// Containers too, as the org delete trigger counts them (000141), so the wait is read here, not from its refusal.
	orgsHoldProjectSQL = `SELECT EXISTS (SELECT 1 FROM database_instances WHERE org_id = ANY($1)) OR EXISTS (SELECT 1 FROM projects WHERE org_id = ANY($1))`
	deleteOrgsSQL      = `DELETE FROM orgs WHERE id = ANY($1)`
	dropGitGrantsSQL   = `DELETE FROM site_git_grants WHERE user_id = $1`
	deleteUserSQL      = `DELETE FROM users WHERE id = $1`
)

// CancelDeletion switches the account back on with the mailed token, inside the grace period only.
func (s *PostgresStore) CancelDeletion(ctx context.Context, cancelHash string, now time.Time) (*Cancelled, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin cancel: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, cancelLockTimeoutSQL); err != nil {
		return nil, fmt.Errorf("bound the cancel's wait: %w", err)
	}
	cancelled := &Cancelled{}
	var suspended, busy bool
	err = tx.QueryRowContext(ctx, cancelClaimSQL, cancelHash, now).Scan(&cancelled.UserID, pq.Array(&cancelled.Queued), &suspended, &busy)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrTokenInvalid
	case isLockNotAvailable(err), err == nil && busy:
		return nil, ErrBusy
	case err != nil:
		return nil, fmt.Errorf("read deletion: %w", err)
	case suspended:
		return nil, ErrSuspended
	}
	if err := tx.QueryRowContext(ctx, switchOnSQL, cancelled.UserID, now).Scan(&cancelled.Email); err != nil {
		return nil, fmt.Errorf("switch the account on: %w", err)
	}
	if _, err := tx.ExecContext(ctx, startRestoreSQL, cancelled.UserID, s.leaseSeconds()); err != nil {
		return nil, fmt.Errorf("start the restore: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit cancel: %w", err)
	}
	return cancelled, nil
}

// FinishCancel ends a cancel's restore, so the account takes a new request.
func (s *PostgresStore) FinishCancel(ctx context.Context, userID string) error {
	if _, err := s.db.ExecContext(ctx, finishRestoreSQL, userID); err != nil {
		return fmt.Errorf("finish the restore: %w", err)
	}
	return nil
}

// KeepRestoring leaves the restore open with the projects still to bring back.
func (s *PostgresStore) KeepRestoring(ctx context.Context, userID string, projects []string) error {
	if _, err := s.db.ExecContext(ctx, keepRestoringSQL, userID, pq.Array(projects)); err != nil {
		return fmt.Errorf("keep the restore open: %w", err)
	}
	return nil
}

// StaleRestores claims, under a new lease, every restore whose cancel stopped before it finished.
func (s *PostgresStore) StaleRestores(ctx context.Context) ([]Cancelled, error) {
	rows, err := s.db.QueryContext(ctx, staleRestoresSQL, s.leaseSeconds())
	if err != nil {
		return nil, fmt.Errorf("claim unfinished restores: %w", err)
	}
	defer rows.Close()
	var stale []Cancelled
	for rows.Next() {
		var cancelled Cancelled
		if err := rows.Scan(&cancelled.UserID, pq.Array(&cancelled.Queued)); err != nil {
			return nil, err
		}
		stale = append(stale, cancelled)
	}
	return stale, rows.Err()
}

// PendingDeletions lists every pending deletion, due or not.
func (s *PostgresStore) PendingDeletions(ctx context.Context) ([]Due, error) {
	rows, err := s.db.QueryContext(ctx, pendingListSQL)
	if err != nil {
		return nil, fmt.Errorf("list pending deletions: %w", err)
	}
	defer rows.Close()
	var pending []Due
	for rows.Next() {
		var due Due
		if err := rows.Scan(&due.UserID, &due.RequestedBy, &due.DueAt, pq.Array(&due.Scheduled)); err != nil {
			return nil, err
		}
		pending = append(pending, due)
	}
	return pending, rows.Err()
}

// PurgeAccount removes a due account and the orgs it owned alone, once no project is left in them.
// Audit rows, abuse records and credit-grant claims carry no foreign key to the account and stay.
func (s *PostgresStore) PurgeAccount(ctx context.Context, userID string, now time.Time) (*Purged, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin purge: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockRows(ctx, tx, lockOwnedOrgsSQL, userID); err != nil {
		return nil, err
	}
	purged := &Purged{UserID: userID}
	var due time.Time
	err = tx.QueryRowContext(ctx, purgeClaimSQL, userID).Scan(&due, &purged.Email)
	if errors.Is(err, sql.ErrNoRows) || err == nil && due.After(now) {
		return nil, ErrNotDue
	}
	if err != nil {
		return nil, fmt.Errorf("read deletion: %w", err)
	}
	if purged.Orgs, err = claimSoloOrgs(ctx, tx, userID); err != nil {
		return nil, err
	}
	if err := removeAccount(ctx, tx, userID, purged.Orgs); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit purge: %w", err)
	}
	return purged, nil
}

// claimSoloOrgs returns the ids of the account's orgs, locked by the caller, or why they cannot go yet.
func claimSoloOrgs(ctx context.Context, tx *sql.Tx, userID string) ([]string, error) {
	orgs, err := ownedOrgs(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, org := range orgs {
		if org.OtherMembers > 0 {
			return nil, ErrOrgShared
		}
		if _, err := tx.ExecContext(ctx, orgSlotLockSQL, org.ID); err != nil {
			return nil, fmt.Errorf("lock org project slots: %w", err)
		}
		ids = append(ids, org.ID)
	}
	var holdsProject bool
	if err := tx.QueryRowContext(ctx, orgsHoldProjectSQL, pq.Array(ids)).Scan(&holdsProject); err != nil {
		return nil, fmt.Errorf("read org projects: %w", err)
	}
	if holdsProject {
		return nil, ErrProjectsRemain
	}
	return ids, nil
}

func removeAccount(ctx context.Context, tx *sql.Tx, userID string, orgIDs []string) error {
	if _, err := tx.ExecContext(ctx, dropInvitesSQL, userID); err != nil {
		return fmt.Errorf("drop invites: %w", err)
	}
	if _, err := tx.ExecContext(ctx, deleteOrgsSQL, pq.Array(orgIDs)); err != nil {
		if isForeignKeyViolation(err) {
			// The org trigger's refusal past the check above: a restore into a new project of the org is running.
			return ErrRestoreRunning
		}
		return fmt.Errorf("delete orgs: %w", err)
	}
	if _, err := tx.ExecContext(ctx, dropGitGrantsSQL, userID); err != nil {
		return fmt.Errorf("drop git grants: %w", err)
	}
	if _, err := tx.ExecContext(ctx, deleteUserSQL, userID); err != nil {
		return fmt.Errorf("delete account: %w", err)
	}
	return nil
}

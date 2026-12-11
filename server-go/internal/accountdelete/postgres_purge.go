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
	// A cancel waits this long for a project being scheduled, then answers busy with its token unspent.
	cancelLockTimeoutSQL = `SET LOCAL lock_timeout = '5s'`
	holdPendingSQL       = `SELECT 1 FROM account_deletions WHERE user_id = $1 AND status = 'pending' FOR SHARE`
	cancelClaimSQL       = `SELECT d.user_id, d.scheduled_projects, EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = d.user_id) FROM account_deletions d WHERE d.cancel_hash = $1 AND d.status = 'pending' AND d.due_at > $2 FOR UPDATE OF d`
	switchOnSQL          = `UPDATE users SET active = true, updated_at = $2 WHERE id = $1 RETURNING email`
	dropDeletionSQL      = `DELETE FROM account_deletions WHERE user_id = $1`
	pendingListSQL       = `SELECT user_id, requested_by, due_at, scheduled_projects FROM account_deletions WHERE status = 'pending' ORDER BY due_at, user_id`
	purgeClaimSQL        = `SELECT d.due_at, u.email FROM account_deletions d JOIN users u ON u.id = d.user_id WHERE d.user_id = $1 AND d.status = 'pending' FOR UPDATE`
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
	var suspended bool
	err = tx.QueryRowContext(ctx, cancelClaimSQL, cancelHash, now).Scan(&cancelled.UserID, pq.Array(&cancelled.Scheduled), &suspended)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrTokenInvalid
	case isLockNotAvailable(err):
		return nil, ErrBusy
	case err != nil:
		return nil, fmt.Errorf("read deletion: %w", err)
	case suspended:
		return nil, ErrSuspended
	}
	if err := tx.QueryRowContext(ctx, switchOnSQL, cancelled.UserID, now).Scan(&cancelled.Email); err != nil {
		return nil, fmt.Errorf("switch the account on: %w", err)
	}
	if _, err := tx.ExecContext(ctx, dropDeletionSQL, cancelled.UserID); err != nil {
		return nil, fmt.Errorf("drop the deletion: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit cancel: %w", err)
	}
	return cancelled, nil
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
			// A restore into a new project of the org is still running.
			return ErrProjectsRemain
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

// HoldPending share-locks the pending deletion's row in a transaction the release ends. The cancel's
// claim locks the row for update, so it waits for the hold, and a hold taken after a cancel finds no row.
func (s *PostgresStore) HoldPending(ctx context.Context, userID string) (bool, func(), error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, nil, fmt.Errorf("begin hold: %w", err)
	}
	var found int
	err = tx.QueryRowContext(ctx, holdPendingSQL, userID).Scan(&found)
	if err != nil {
		_ = tx.Rollback()
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil, nil
		}
		return false, nil, fmt.Errorf("hold the deletion: %w", err)
	}
	return true, func() { _ = tx.Rollback() }, nil
}

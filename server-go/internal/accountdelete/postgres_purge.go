package accountdelete

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/lib/pq"
)

const (
	// The claims below are short; a cancel waits this long for one, then answers busy with its token unspent.
	cancelLockTimeoutSQL = `SET LOCAL lock_timeout = '5s'`
	// busy is whether a project of the deletion is being scheduled under an unexpired lease.
	cancelClaimSQL = `SELECT d.user_id, d.queued_projects, d.restore_due, EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = d.user_id), COALESCE(d.busy_until > now(), false) FROM account_deletions d WHERE d.cancel_hash = $1 AND d.status = 'pending' AND d.due_at > $2 FOR UPDATE OF d`
	switchOnSQL    = `UPDATE users SET active = true, updated_at = $2 WHERE id = $1 RETURNING email`
	// The token is spent and the row kept, restoring, under a lease, until the projects are back.
	startRestoreSQL = `UPDATE account_deletions SET status = 'restoring', cancel_hash = NULL, busy_until = now() + make_interval(secs => $2) WHERE user_id = $1`
	// free is false while a schedule of the cancelled deletion may still run: its lease token is set and it
	// was taken less than two leases ago.
	lockRestoreSQL   = `SELECT queued_projects, busy_token IS NULL OR busy_since < now() - make_interval(secs => 2 * $2) FROM account_deletions WHERE user_id = $1 AND status = 'restoring' FOR UPDATE`
	finishRestoreSQL = `DELETE FROM account_deletions WHERE user_id = $1 AND status = 'restoring'`
	// The lease ends now, so the sweep's next pass retries what did not come back.
	keepRestoringSQL    = `UPDATE account_deletions SET queued_projects = $2, restore_due = restore_due - $3::text[], busy_until = now() WHERE user_id = $1 AND status = 'restoring'`
	staleRestoresSQL    = `UPDATE account_deletions SET busy_until = now() + make_interval(secs => $1) WHERE status = 'restoring' AND (busy_until IS NULL OR busy_until <= now()) RETURNING user_id, queued_projects, restore_due`
	recordRestoreDueSQL = `UPDATE account_deletions SET restore_due = restore_due || jsonb_build_object($2::text, $3::text) WHERE user_id = $1 AND status = 'restoring' AND NOT jsonb_exists(restore_due, $2)`
	pendingListSQL      = `SELECT user_id, requested_by, due_at, scheduled_projects FROM account_deletions WHERE status = 'pending' ORDER BY due_at, user_id`
	purgeClaimSQL       = `SELECT d.due_at, u.email FROM account_deletions d JOIN users u ON u.id = d.user_id WHERE d.user_id = $1 AND d.status = 'pending' FOR UPDATE`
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
	var restoreDue []byte
	err = tx.QueryRowContext(ctx, cancelClaimSQL, cancelHash, now).Scan(&cancelled.UserID, pq.Array(&cancelled.Queued), &restoreDue, &suspended, &busy)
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
	if cancelled.RestoreDue, err = decodeRestoreDue(restoreDue); err != nil {
		return nil, err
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

// EndRestore takes the settled projects off the restore and ends it once nothing is left and no schedule of the
// cancelled deletion may still run; otherwise the restore stays open and the sweep's next pass retries it.
func (s *PostgresStore) EndRestore(ctx context.Context, userID string, settled []string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin end of restore: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var queued []string
	var free bool
	err = tx.QueryRowContext(ctx, lockRestoreSQL, userID, s.leaseSeconds()).Scan(pq.Array(&queued), &free)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock the restore: %w", err)
	}
	remaining := slices.DeleteFunc(queued, func(id string) bool { return slices.Contains(settled, id) })
	ended := len(remaining) == 0 && free
	query, args := keepRestoringSQL, []any{userID, pq.Array(nonNil(remaining)), pq.Array(nonNil(settled))}
	if ended {
		query, args = finishRestoreSQL, []any{userID}
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return false, fmt.Errorf("end the restore: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit end of restore: %w", err)
	}
	return ended, nil
}

// RecordRestoreDue keeps, the first time only, the due date of the project's deletion the restore will cancel.
func (s *PostgresStore) RecordRestoreDue(ctx context.Context, userID, projectID string, due time.Time) error {
	if _, err := s.db.ExecContext(ctx, recordRestoreDueSQL, userID, projectID, due.UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("record the deletion the restore cancels: %w", err)
	}
	return nil
}

func decodeRestoreDue(raw []byte) (map[string]time.Time, error) {
	text := map[string]string{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, fmt.Errorf("read the restore's due dates: %w", err)
		}
	}
	due := make(map[string]time.Time, len(text))
	for projectID, value := range text {
		at, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return nil, fmt.Errorf("read the restore's due date of %s: %w", projectID, err)
		}
		due[projectID] = at
	}
	return due, nil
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
		var restoreDue []byte
		if err := rows.Scan(&cancelled.UserID, pq.Array(&cancelled.Queued), &restoreDue); err != nil {
			return nil, err
		}
		if cancelled.RestoreDue, err = decodeRestoreDue(restoreDue); err != nil {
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

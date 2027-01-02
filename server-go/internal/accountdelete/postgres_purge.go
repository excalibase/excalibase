package accountdelete

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/lib/pq"
)

const (
	// The claims below are short; a cancel waits this long for one, then answers busy with its token unspent.
	cancelLockTimeoutSQL = `SET LOCAL lock_timeout = '5s'`
	// markedForDeletionSQL is a project i that bears the mark of a delete: scheduled, or recorded and still stopping.
	markedForDeletionSQL = `(i.status = 'PENDING_DELETION' OR (i.pause_reason = 'deletion' AND (i.status IN ('PAUSING', 'PAUSED') OR (i.no_database AND i.status = 'ACTIVE'))))`
	// busy is whether a project of the deletion is being scheduled under an unexpired lease.
	// The database's clock ends the grace, the clock the project sweep's claim reads (pg_account_restore_guard.go).
	cancelClaimSQL = `SELECT d.user_id, d.queued_projects || ARRAY(SELECT i.project_id FROM database_instances i WHERE i.project_id = ANY(d.scheduled_projects) AND i.project_id <> ALL(d.queued_projects) AND (i.status = 'PENDING_DELETION' OR (i.pause_reason = 'deletion' AND (i.status IN ('PAUSING', 'PAUSED') OR (i.no_database AND i.status = 'ACTIVE')))) ORDER BY i.project_id), EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = d.user_id), COALESCE(d.busy_until > now(), false) FROM account_deletions d WHERE d.cancel_hash = $1 AND d.status = 'pending' AND (d.due_at > now() OR d.link_owed) FOR UPDATE OF d`
	switchOnSQL    = `UPDATE users SET active = true, updated_at = $2 WHERE id = $1 RETURNING email`
	// The token is spent and the row kept, restoring, under a lease, until the projects are back. A queued project
	// pending deletion now, with no date its schedule recorded, keeps today's date: the account was off since the
	// request, so only the deletion set it. The last value bounds the deletions a schedule that died could have set.
	startRestoreSQL = `UPDATE account_deletions d SET status = 'restoring', queued_projects = $3, cancel_hash = NULL, link_owed = false, restored_at = now(), busy_until = now() + make_interval(secs => $2), restore_due = COALESCE((SELECT jsonb_object_agg(i.project_id, i.deletion_due_at) FROM database_instances i WHERE i.project_id = ANY($3) AND i.status = 'PENDING_DELETION' AND i.deletion_due_at IS NOT NULL), '{}'::jsonb) || d.restore_due WHERE d.user_id = $1 RETURNING d.restore_due, GREATEST(d.restored_at, d.busy_since + make_interval(secs => 2 * $2)), d.requested_at, d.restored_at`
	// free is false while a schedule of the cancelled deletion may still run: its lease token is set and it
	// was taken less than two leases ago.
	lockRestoreSQL   = `SELECT queued_projects, busy_token IS NULL OR busy_since < now() - make_interval(secs => 2 * $2) FROM account_deletions WHERE user_id = $1 AND status = 'restoring' FOR UPDATE`
	finishRestoreSQL = `DELETE FROM account_deletions WHERE user_id = $1 AND status = 'restoring'`
	// The lease ends now, so the sweep's next pass retries what did not come back.
	keepRestoringSQL          = `UPDATE account_deletions SET queued_projects = $2, restore_due = restore_due - $3::text[], busy_until = now() WHERE user_id = $1 AND status = 'restoring'`
	staleRestoresSQL          = `UPDATE account_deletions SET busy_until = now() + make_interval(secs => $1) WHERE status = 'restoring' AND (busy_until IS NULL OR busy_until <= now()) RETURNING user_id, queued_projects, restore_due, GREATEST(restored_at, busy_since + make_interval(secs => 2 * $1)), requested_at, restored_at`
	accountDeletionRequestSQL = `SELECT a.requested_at FROM database_instances d JOIN orgs o ON o.id = d.org_id JOIN account_deletions a ON a.user_id = o.owner_id WHERE d.project_id = $1 AND a.status = 'pending'`
	pendingListSQL            = `SELECT user_id, requested_by, due_at, scheduled_projects, delete_now FROM account_deletions WHERE status = 'pending' ORDER BY due_at, user_id`
	// The database's clock ends the grace, as it does for the cancel.
	// An admin delete has no grace, so a host clock ahead of the database never holds it back.
	purgeClaimSQL = `SELECT u.email, d.requested_by, d.delete_now FROM account_deletions d JOIN users u ON u.id = d.user_id WHERE d.user_id = $1 AND d.status = 'pending' AND (d.requested_by <> 'self' OR d.delete_now OR (d.due_at <= now() AND d.cancel_hash IS NOT NULL AND NOT d.link_owed)) FOR UPDATE`
	// Asked in its own statement once the account row is locked: a suspension that committed while the claim waited
	// for that lock is seen only by a new statement.
	heldSQL = `SELECT EXISTS (SELECT 1 FROM abuse_suspensions WHERE user_id = $1)`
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
	err = tx.QueryRowContext(ctx, cancelClaimSQL, cancelHash).Scan(&cancelled.UserID, pq.Array(&cancelled.Queued), &suspended, &busy)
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
	if err := restoreKeptDates(ctx, tx, cancelled.UserID); err != nil {
		return nil, err
	}
	var restoreDue []byte
	var unrecordedBefore, restoredAt sql.NullTime
	if err := tx.QueryRowContext(ctx, startRestoreSQL, cancelled.UserID, s.leaseSeconds(), pq.Array(nonNil(cancelled.Queued))).Scan(&restoreDue, &unrecordedBefore, &cancelled.RequestedAt, &restoredAt); err != nil {
		return nil, fmt.Errorf("start the restore: %w", err)
	}
	cancelled.UnrecordedBefore, cancelled.RestoredAt = unrecordedBefore.Time, restoredAt.Time
	if cancelled.RestoreDue, err = decodeRestoreDue(restoreDue); err != nil {
		return nil, err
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
		var unrecordedBefore, restoredAt sql.NullTime
		if err := rows.Scan(&cancelled.UserID, pq.Array(&cancelled.Queued), &restoreDue, &unrecordedBefore, &cancelled.RequestedAt, &restoredAt); err != nil {
			return nil, err
		}
		cancelled.UnrecordedBefore, cancelled.RestoredAt = unrecordedBefore.Time, restoredAt.Time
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
		if err := rows.Scan(&due.UserID, &due.RequestedBy, &due.DueAt, pq.Array(&due.Scheduled), &due.DeleteNow); err != nil {
			return nil, err
		}
		pending = append(pending, due)
	}
	return pending, rows.Err()
}

// PurgeAccount removes a due account and the orgs it owned alone, once no project is left in them.
// Audit rows, abuse records and credit-grant claims carry no foreign key to the account and stay.
func (s *PostgresStore) PurgeAccount(ctx context.Context, userID string) (*Purged, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin purge: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockRows(ctx, tx, lockOwnedOrgsSQL, userID); err != nil {
		return nil, err
	}
	purged := &Purged{UserID: userID}
	if err := claimPurge(ctx, tx, purged); err != nil {
		return nil, err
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

// claimPurge locks a due deletion. The holder's own waiting one is held while the account is suspended (EXC-1134),
// so waiting out the grace is no way back in under the same address. A delete-now is carried out all the same, as is
// an admin's delete; a hold still there at the deadline becomes a delete-now (ExpireHolds).
func claimPurge(ctx context.Context, tx *sql.Tx, purged *Purged) error {
	var requestedBy string
	var deleteNow bool
	err := tx.QueryRowContext(ctx, purgeClaimSQL, purged.UserID).Scan(&purged.Email, &requestedBy, &deleteNow)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotDue
	}
	if err != nil {
		return fmt.Errorf("read deletion: %w", err)
	}
	if requestedBy != RequestedBySelf || deleteNow {
		return nil
	}
	var held bool
	if err := tx.QueryRowContext(ctx, heldSQL, purged.UserID).Scan(&held); err != nil {
		return fmt.Errorf("read the suspension: %w", err)
	}
	if held {
		return ErrSuspended
	}
	return nil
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

// A copy the deletion shortened ends exactly on day 20 of its request (account_deletion_deadline, migration
// 000211), so only those get their 13 days back: one deleted on purpose, or already due, stays as it is.
const (
	restoreKeptDatabasesSQL = `UPDATE retained_backups b SET purge_after = b.deleted_at + make_interval(secs => $2) FROM account_deletions d JOIN orgs o ON o.owner_id = d.user_id WHERE d.user_id = $1 AND b.org_id = o.id AND b.purge_after = d.requested_at + interval '20 days' AND b.purge_after > now()`
	restoreKeptServicesSQL  = `UPDATE retained_service_backups b SET retained_until = b.deleted_at + make_interval(secs => $2) FROM account_deletions d JOIN orgs o ON o.owner_id = d.user_id WHERE d.user_id = $1 AND b.org_id = o.id AND b.retained_until = d.requested_at + interval '20 days' AND b.retained_until > now()`
	// The same two for one org a staff hand over moves (EXC-1324).
	restoreOrgKeptDatabasesSQL = `UPDATE retained_backups b SET purge_after = b.deleted_at + make_interval(secs => $2) FROM account_deletions d JOIN orgs o ON o.owner_id = d.user_id WHERE d.user_id = $1 AND b.org_id = o.id AND b.purge_after = d.requested_at + interval '20 days' AND b.purge_after > now() AND o.id = $3`
	restoreOrgKeptServicesSQL  = `UPDATE retained_service_backups b SET retained_until = b.deleted_at + make_interval(secs => $2) FROM account_deletions d JOIN orgs o ON o.owner_id = d.user_id WHERE d.user_id = $1 AND b.org_id = o.id AND b.retained_until = d.requested_at + interval '20 days' AND b.retained_until > now() AND o.id = $3`
)

// restoreKeptDates runs with a cancel: what was deleted by itself keeps its own retention again (EXC-1134).
func restoreKeptDates(ctx context.Context, tx *sql.Tx, userID string) error {
	for _, query := range []string{restoreKeptDatabasesSQL, restoreKeptServicesSQL} {
		if _, err := tx.ExecContext(ctx, query, userID, storage.RetainedServiceBackupPeriod.Seconds()); err != nil {
			return fmt.Errorf("give the kept backups their date back: %w", err)
		}
	}
	return nil
}

// AccountDeletionDay answers, for a project of an account whose deletion is pending, the day the account was
// promised to be gone: the grace period after the request (EXC-1260).
func (s *PostgresStore) AccountDeletionDay(ctx context.Context, projectID string) (time.Time, bool, error) {
	var requestedAt time.Time
	err := s.db.QueryRowContext(ctx, accountDeletionRequestSQL, projectID).Scan(&requestedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return time.Time{}, false, nil
	case err != nil:
		return time.Time{}, false, fmt.Errorf("read the account deletion of %s: %w", projectID, err)
	}
	return requestedAt.Add(GracePeriod), true, nil
}

package accountdelete

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// The delete-now choice during the grace period (EXC-1111c). Every lookup is by the digest of a mailed token and
// ends at the same ErrTokenInvalid for an unknown, spent, expired or past-grace token, so a guess learns nothing.
const (
	// The database's clock ends the grace, as it does for the cancel. A held deletion (suspended, or owed a new link)
	// keeps delete now open past it, until day 20: a suspension never takes that choice away (EXC-1134).
	pendingAccountSQL = `SELECT user_id FROM account_deletions WHERE cancel_hash = $1 AND status = 'pending' AND delete_now = false AND (due_at > now() OR link_owed OR EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = account_deletions.user_id))`
	pendingByLinkSQL  = `SELECT user_id FROM account_deletions WHERE confirm_hash = $1 AND status = 'pending' AND delete_now = false AND (due_at > now() OR link_owed OR EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = account_deletions.user_id)) AND now_confirm_by > now()`
	// The second link replaces any earlier one: only the newest mailed link works.
	saveExpediteConfirmSQL = `WITH opened AS (UPDATE account_deletions SET confirm_hash = $2, now_confirm_by = $3 WHERE cancel_hash = $1 AND status = 'pending' AND delete_now = false AND (due_at > now() OR link_owed OR EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = account_deletions.user_id)) RETURNING user_id) SELECT u.email FROM opened o JOIN users u ON u.id = o.user_id`
	// busy is whether a project of the deletion is being scheduled under an unexpired lease: the expedite waits it out like a cancel.
	expediteClaimSQL = `SELECT COALESCE(busy_until > now(), false) FROM account_deletions WHERE user_id = $1 AND status = 'pending' AND delete_now = false AND (due_at > now() OR link_owed OR EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = account_deletions.user_id)) AND ((cancel_hash = NULLIF($2, '')) OR (confirm_hash = NULLIF($3, '') AND now_confirm_by > now())) FOR UPDATE`
	// Nothing is left to cancel or to confirm; the date is the database's now, as the purge reads it.
	expediteSQL = `UPDATE account_deletions SET delete_now = true, due_at = now(), cancel_hash = NULL, confirm_hash = NULL, now_confirm_by = NULL, link_owed = false, scheduled_projects = $2 WHERE user_id = $1 AND status = 'pending'`
)

// PendingAccount names the account of a cancel token that still works.
func (s *PostgresStore) PendingAccount(ctx context.Context, cancelHash string) (string, error) {
	return lookupUser(ctx, s.db, pendingAccountSQL, cancelHash)
}

func lookupUser(ctx context.Context, q querier, query, hash string) (string, error) {
	var userID string
	err := q.QueryRowContext(ctx, query, hash).Scan(&userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", ErrTokenInvalid
	case err != nil:
		return "", fmt.Errorf("read pending deletion: %w", err)
	}
	return userID, nil
}

// SaveExpediteConfirm opens the second mailed link and answers the address it goes to.
func (s *PostgresStore) SaveExpediteConfirm(ctx context.Context, cancelHash, confirmHash string, confirmBy time.Time) (string, error) {
	var address string
	err := s.db.QueryRowContext(ctx, saveExpediteConfirmSQL, cancelHash, confirmHash, confirmBy).Scan(&address)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", ErrTokenInvalid
	case err != nil:
		return "", fmt.Errorf("save the delete-now confirmation: %w", err)
	}
	return address, nil
}

// ExpediteDeletion makes a pending deletion due at once and lists every project of the orgs it owned alone.
func (s *PostgresStore) ExpediteDeletion(ctx context.Context, key ExpediteKey) (*Expedited, error) {
	lookup, hash := pendingAccountSQL, key.CancelHash
	if key.CancelHash == "" {
		lookup, hash = pendingByLinkSQL, key.ConfirmHash
	}
	userID, err := lookupUser(ctx, s.db, lookup, hash)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin delete now: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, cancelLockTimeoutSQL); err != nil {
		return nil, fmt.Errorf("bound the delete now's wait: %w", err)
	}
	// The locks a request takes, in its order: orgs, the account, then the deletion's row.
	holdings, user, err := readHoldings(ctx, tx, userID, true)
	if err != nil {
		return nil, expediteLockError(err)
	}
	if err := claimExpedite(ctx, tx, userID, key, holdings); err != nil {
		return nil, err
	}
	projects := make([]string, 0, len(holdings.Projects))
	for _, project := range holdings.Projects {
		projects = append(projects, project.ID)
	}
	if _, err := tx.ExecContext(ctx, expediteSQL, userID, pq.Array(projects)); err != nil {
		return nil, fmt.Errorf("make the deletion due: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit delete now: %w", err)
	}
	return &Expedited{UserID: userID, Email: user.email, Projects: projects}, nil
}

// claimExpedite locks the deletion's row and refuses a token that no longer works and a project being scheduled
// right now. A project with deletion protection on refuses it too; a suspension does not.
func claimExpedite(ctx context.Context, tx *sql.Tx, userID string, key ExpediteKey, holdings *Holdings) error {
	var busy bool
	err := tx.QueryRowContext(ctx, expediteClaimSQL, userID, key.CancelHash, key.ConfirmHash).Scan(&busy)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrTokenInvalid
	case isLockNotAvailable(err), err == nil && busy:
		return ErrBusy
	case err != nil:
		return fmt.Errorf("read the deletion to make it due: %w", err)
	}
	// Delete now ends the cancel link, the only way back: never for an organization somebody else uses. The org
	// rows are locked, so access given meanwhile has either committed and is read, or waits.
	if shared := holdings.SharedOrgs(); len(shared) > 0 {
		return &SharedOrgsError{Orgs: shared, DuringGrace: true}
	}
	if protected := holdings.ProtectedProjects(); len(protected) > 0 {
		return &ProtectedProjectsError{Projects: protected}
	}
	return nil
}

func expediteLockError(err error) error {
	if isLockNotAvailable(err) {
		return ErrBusy
	}
	return err
}

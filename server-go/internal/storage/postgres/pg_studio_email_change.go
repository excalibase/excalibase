package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Studio account changes of address (EXC-988). Each query is one literal.
const (
	undoOpenSQL             = `SELECT EXISTS (SELECT 1 FROM studio_email_changes WHERE user_id = $1 AND confirmed_at IS NOT NULL AND reverted_at IS NULL AND revert_expires_at > $2)`
	dropOpenEmailChangesSQL = `DELETE FROM studio_email_changes WHERE user_id = $1 AND confirmed_at IS NULL`
	insertEmailChangeSQL    = `INSERT INTO studio_email_changes (user_id, old_email, new_email, token_hash, requested_at, expires_at) VALUES ($1, $2, $3, $4, $5, $6)`
	pendingEmailChangeSQL   = `SELECT id, user_id, old_email, new_email, requested_at, expires_at FROM studio_email_changes
		WHERE user_id = $1 AND confirmed_at IS NULL AND expires_at > $2`
	// The link is spent only by the account that asked for it, and not while an earlier change can still be undone.
	// The cut-off is the request less the longest a session lives ($6 seconds): a session the mover stole
	// before asking was made no earlier. Never the oldest access key, which may be years old.
	claimEmailChangeSQL = `UPDATE studio_email_changes SET confirmed_at = $3, revert_hash = $4, revert_expires_at = $5,
		cut_off = requested_at - make_interval(secs => $6)
		WHERE token_hash = $1 AND user_id = $2 AND confirmed_at IS NULL AND expires_at > $3
		AND NOT EXISTS (SELECT 1 FROM studio_email_changes done WHERE done.user_id = $2 AND done.confirmed_at IS NOT NULL AND done.reverted_at IS NULL AND done.revert_expires_at > $3)
		RETURNING id, user_id, old_email, new_email, requested_at, expires_at`
	moveUserEmailSQL = `UPDATE users SET email = $3, email_verified_at = $4, updated_at = $4, security_changed_at = $4
		WHERE id = $1 AND lower(email) = lower($2) AND kind = 'human'`
	spendPasswordResetsSQL     = `UPDATE password_resets SET consumed_at = $2 WHERE user_id = $1 AND consumed_at IS NULL`
	spendEmailVerificationsSQL = `UPDATE email_verifications SET consumed_at = $2 WHERE user_id = $1 AND consumed_at IS NULL`
	claimEmailRevertSQL        = `UPDATE studio_email_changes SET reverted_at = $2
		WHERE revert_hash = $1 AND reverted_at IS NULL AND confirmed_at IS NOT NULL AND revert_expires_at > $2
		RETURNING id, user_id, old_email, new_email, requested_at, expires_at`
	// The generation moves on in the statement that first locks the user row, so a credential
	// made by a request that read the old one is refused, or lands before the revokes below run.
	revertUserEmailSQL = `UPDATE users SET email = $3, email_verified_at = $4, password_hash = $5, updated_at = $4, security_changed_at = $4, credential_generation = credential_generation + 1
		WHERE id = $1 AND lower(email) = lower($2) AND kind = 'human'`
	// A provider account links to an existing one only by the address it holds,
	// so every link made to the moved-to address goes with the undo.
	unlinkMovedIdentitiesSQL = `DELETE FROM studio_identities WHERE user_id = $1 AND lower(email) = lower($2)`
	// A second step set up since the cut-off may be the mover's; one set up before stays the owner's.
	dropRecentSecondStepSQL = `DELETE FROM studio_mfa WHERE user_id = $1 AND (created_at >= $2 OR enrolled_at >= $2)`
	dropRecoveryCodesSQL    = `DELETE FROM studio_mfa_recovery_codes WHERE user_id = $1`
	// The cut-off of an undo, set at confirm.
	undoCutOffSQL = `SELECT cut_off FROM studio_email_changes WHERE id = $1`
	// The account's last undo within the review window: its cut-off and when it ran.
	lastUndoSQL = `SELECT id, cut_off, reverted_at FROM studio_email_changes
		WHERE user_id = $1 AND reverted_at IS NOT NULL AND reverted_at > $2 ORDER BY reverted_at DESC LIMIT 1`
	// Sessions end in the commit that moves the address, so no request signs in with one after it.
	endSessionsSQL = `DELETE FROM access_tokens WHERE user_id = $1 AND 'session' = ANY (SELECT btrim(scope) FROM unnest(string_to_array(scopes, ',')) AS scope)`
)

func (s *Store) CreateStudioEmailChange(ctx context.Context, change *domain.StudioEmailChange, tokenHash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var undoOpen bool
	if err := tx.QueryRowContext(ctx, undoOpenSQL, change.UserID, change.RequestedAt.UTC()).Scan(&undoOpen); err != nil {
		return err
	}
	if undoOpen {
		return storage.ErrStudioEmailChangeTooSoon
	}
	if _, err := tx.ExecContext(ctx, dropOpenEmailChangesSQL, change.UserID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, insertEmailChangeSQL, change.UserID, change.OldEmail, change.NewEmail, tokenHash,
		change.RequestedAt.UTC(), change.ExpiresAt.UTC()); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) PendingStudioEmailChange(ctx context.Context, userID string, now time.Time) (*domain.StudioEmailChange, error) {
	change, err := scanEmailChange(s.db.QueryRowContext(ctx, pendingEmailChangeSQL, userID, now.UTC()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return change, err
}

func (s *Store) CancelStudioEmailChange(ctx context.Context, userID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, dropOpenEmailChangesSQL, userID)
	if err != nil {
		return false, err
	}
	dropped, err := res.RowsAffected()
	return dropped > 0, err
}

func (s *Store) ConfirmStudioEmailChange(ctx context.Context, userID, tokenHash, revertHash string, now time.Time) (*domain.StudioEmailChange, error) {
	now = now.UTC()
	revertUntil := now.Add(domain.StudioEmailRevertTTL)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	change, err := scanEmailChange(tx.QueryRowContext(ctx, claimEmailChangeSQL, tokenHash, userID, now, revertHash, revertUntil,
		domain.StudioSessionTTL.Seconds()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, storage.ErrStudioEmailChangeInvalid
	}
	if err != nil {
		return nil, err
	}
	if err := moveEmail(ctx, tx, addressMove{query: moveUserEmailSQL, userID: change.UserID, from: change.OldEmail, to: change.NewEmail}, now); err != nil {
		return nil, err
	}
	if err := spendAccountLinks(ctx, tx, change.UserID, now); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, endSessionsSQL, change.UserID); err != nil {
		return nil, err
	}
	change.ConfirmedAt, change.RevertExpiresAt = &now, &revertUntil
	return change, tx.Commit()
}

// RevertStudioEmailChange runs the undo again when Postgres aborts it as a deadlock: a write by a service account
// the mover keyed holds its key, then waits on the owners' rows the undo holds, and could otherwise keep the undo
// from ever finishing. Mail, audit and notices come from the caller, after the commit.
func (s *Store) RevertStudioEmailChange(ctx context.Context, revertHash, passwordHash string, now time.Time) (*domain.StudioEmailRevert, error) {
	return retryConflicts(ctx, undoRetry, func() (*domain.StudioEmailRevert, error) {
		return s.revertStudioEmailChange(ctx, revertHash, passwordHash, now.UTC())
	})
}

func (s *Store) revertStudioEmailChange(ctx context.Context, revertHash, passwordHash string, now time.Time) (*domain.StudioEmailRevert, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	change, err := scanEmailChange(tx.QueryRowContext(ctx, claimEmailRevertSQL, revertHash, now))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, storage.ErrStudioEmailChangeInvalid
	}
	if err != nil {
		return nil, err
	}
	if err := credgen.TakeTurn(ctx, tx, change.UserID); err != nil {
		return nil, err
	}
	if err := moveEmail(ctx, tx, addressMove{query: revertUserEmailSQL, userID: change.UserID, from: change.NewEmail, to: change.OldEmail}, now, passwordHash); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, dropOpenEmailChangesSQL, change.UserID); err != nil {
		return nil, err
	}
	undone := &domain.StudioEmailRevert{Change: *change}
	var since time.Time
	if err := tx.QueryRowContext(ctx, undoCutOffSQL, change.ID).Scan(&since); err != nil {
		return nil, err
	}
	scope := revokeScope{changeID: change.ID, userID: change.UserID, newEmail: change.NewEmail, since: since.UTC(), now: now}
	if scope.returned, err = lockHandedOverOrgs(ctx, tx, scope); err != nil {
		return nil, err
	}
	if scope.held, err = lockAddedMembers(ctx, tx, scope); err != nil {
		return nil, err
	}
	if err := revokeUserCredentials(ctx, tx, scope, undone); err != nil {
		return nil, err
	}
	if err := recordListed(ctx, tx, scope); err != nil {
		return nil, err
	}
	if undone.Listed, err = listedCounts(ctx, tx, change.ID); err != nil {
		return nil, err
	}
	return undone, tx.Commit()
}

func (s *Store) UndoneStudioEmailChange(ctx context.Context, userID string, now time.Time, page domain.UndoReviewPage) (*domain.StudioEmailUndoReview, error) {
	review := &domain.StudioEmailUndoReview{Offset: page.Offset, Limit: page.Limit}
	var changeID int64
	err := s.db.QueryRowContext(ctx, lastUndoSQL, userID, now.UTC().Add(-domain.StudioUndoReviewTTL)).Scan(&changeID, &review.Since, &review.RevertedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	review.Since, review.RevertedAt = review.Since.UTC(), review.RevertedAt.UTC()
	if review.Counts, err = listedCounts(ctx, s.db, changeID); err != nil {
		return nil, err
	}
	review.Total = total(review.Counts)
	review.Changes, err = listedPage(ctx, s.db, changeID, page)
	return review, err
}

func execCount(ctx context.Context, tx *sql.Tx, query string, args ...any) (int, error) {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	affected, err := res.RowsAffected()
	return int(affected), err
}

// dropRecentSecondStep removes a second step set up since the cut-off, with its recovery codes.
func dropRecentSecondStep(ctx context.Context, tx *sql.Tx, userID string, since time.Time) (bool, error) {
	dropped, err := execCount(ctx, tx, dropRecentSecondStepSQL, userID, since.UTC())
	if err != nil || dropped == 0 {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, dropRecoveryCodesSQL, userID); err != nil {
		return false, err
	}
	return true, nil
}

// addressMove is one of the two address updates and the account it moves from one address to another.
type addressMove struct {
	query, userID, from, to string
}

// moveEmail runs an address update; it moves the account only while it still
// holds from, and another account holding to refuses it.
func moveEmail(ctx context.Context, tx *sql.Tx, move addressMove, now time.Time, extra ...any) error {
	args := append([]any{move.userID, move.from, move.to, now}, extra...)
	res, err := tx.ExecContext(ctx, move.query, args...)
	if isUniqueViolation(err) {
		return storage.ErrStudioEmailTaken
	}
	if err != nil {
		return err
	}
	moved, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if moved == 0 {
		return storage.ErrStudioEmailChangeInvalid
	}
	return nil
}

// spendAccountLinks ends the account's open reset and verification links: they were mailed to an address it no longer holds.
func spendAccountLinks(ctx context.Context, tx *sql.Tx, userID string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, spendPasswordResetsSQL, userID, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, spendEmailVerificationsSQL, userID, now)
	return err
}

func scanEmailChange(row pgRowScanner) (*domain.StudioEmailChange, error) {
	var change domain.StudioEmailChange
	if err := row.Scan(&change.ID, &change.UserID, &change.OldEmail, &change.NewEmail, &change.RequestedAt, &change.ExpiresAt); err != nil {
		return nil, err
	}
	return &change, nil
}

var _ storage.StudioEmailChangeStore = (*Store)(nil)

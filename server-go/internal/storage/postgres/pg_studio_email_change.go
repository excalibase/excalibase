package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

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
	claimEmailChangeSQL = `UPDATE studio_email_changes SET confirmed_at = $3, revert_hash = $4, revert_expires_at = $5
		WHERE token_hash = $1 AND user_id = $2 AND confirmed_at IS NULL AND expires_at > $3
		AND NOT EXISTS (SELECT 1 FROM studio_email_changes done WHERE done.user_id = $2 AND done.confirmed_at IS NOT NULL AND done.reverted_at IS NULL AND done.revert_expires_at > $3)
		RETURNING id, user_id, old_email, new_email, requested_at, expires_at`
	moveUserEmailSQL = `UPDATE users SET email = $3, email_verified_at = $4, updated_at = $4
		WHERE id = $1 AND lower(email) = lower($2) AND kind = 'human'`
	spendPasswordResetsSQL     = `UPDATE password_resets SET consumed_at = $2 WHERE user_id = $1 AND consumed_at IS NULL`
	spendEmailVerificationsSQL = `UPDATE email_verifications SET consumed_at = $2 WHERE user_id = $1 AND consumed_at IS NULL`
	claimEmailRevertSQL        = `UPDATE studio_email_changes SET reverted_at = $2
		WHERE revert_hash = $1 AND reverted_at IS NULL AND confirmed_at IS NOT NULL AND revert_expires_at > $2
		RETURNING id, user_id, old_email, new_email, requested_at, expires_at`
	revertUserEmailSQL = `UPDATE users SET email = $3, email_verified_at = $4, password_hash = $5, updated_at = $4
		WHERE id = $1 AND lower(email) = lower($2) AND kind = 'human'`
	// A provider account links to an existing one only by the address it holds,
	// so every link made to the moved-to address goes with the undo.
	unlinkMovedIdentitiesSQL = `DELETE FROM studio_identities WHERE user_id = $1 AND lower(email) = lower($2)`
	// An SSH key opens database tunnels without a session, and any key may be the mover's.
	revokeAccountSSHKeysSQL = `UPDATE ssh_keys SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL`
	// A second step set up since the request may be the mover's; one set up before stays the owner's.
	dropRecentSecondStepSQL = `DELETE FROM studio_mfa WHERE user_id = $1 AND (created_at >= $2 OR enrolled_at >= $2)`
	dropRecoveryCodesSQL    = `DELETE FROM studio_mfa_recovery_codes WHERE user_id = $1`
	dropMFAChallengesSQL    = `DELETE FROM studio_mfa_challenges WHERE user_id = $1`
	// Sessions end in the commit that moves the address, so no request signs in with one after it.
	endSessionsSQL  = `DELETE FROM access_tokens WHERE user_id = $1 AND 'session' = ANY (SELECT btrim(scope) FROM unnest(string_to_array(scopes, ',')) AS scope)`
	endAllTokensSQL = `DELETE FROM access_tokens WHERE user_id = $1`
	// Keys and tokens the account made work without its sessions; the undo takes every one.
	revokeMadeServiceAccountKeysSQL = `UPDATE service_account_keys SET status = 'revoked', revoked_at = $2 WHERE created_by = $1 AND status = 'active'`
	dropMadeStorageKeysSQL          = `DELETE FROM storage_s3_keys WHERE created_by = $1`
	dropMadeDeployTokensSQL         = `DELETE FROM site_deploy_tokens WHERE created_by = $1`
	dropRecentPendingInvitesSQL     = `DELETE FROM pending_invites WHERE invited_by = $1 AND created_at >= $2`
	dropRecentEmailInvitesSQL       = `DELETE FROM email_invites WHERE inviter_user_id = $1 AND created_at >= $2 AND consumed_at IS NULL`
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
	change, err := scanEmailChange(tx.QueryRowContext(ctx, claimEmailChangeSQL, tokenHash, userID, now, revertHash, revertUntil))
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

func (s *Store) RevertStudioEmailChange(ctx context.Context, revertHash, passwordHash string, now time.Time) (*domain.StudioEmailRevert, error) {
	now = now.UTC()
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
	if err := moveEmail(ctx, tx, addressMove{query: revertUserEmailSQL, userID: change.UserID, from: change.NewEmail, to: change.OldEmail}, now, passwordHash); err != nil {
		return nil, err
	}
	if err := spendAccountLinks(ctx, tx, change.UserID, now); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, unlinkMovedIdentitiesSQL, change.UserID, change.NewEmail); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, dropOpenEmailChangesSQL, change.UserID); err != nil {
		return nil, err
	}
	undone, err := closeWaysBackIn(ctx, tx, change, now)
	if err != nil {
		return nil, err
	}
	return undone, tx.Commit()
}

// closeWaysBackIn takes from the account everything that could reach it without
// the address: tokens, every key it made, and invites and a second step set up
// since the request.
func closeWaysBackIn(ctx context.Context, tx *sql.Tx, change *domain.StudioEmailChange, now time.Time) (*domain.StudioEmailRevert, error) {
	undone := &domain.StudioEmailRevert{Change: *change}
	userID, since := change.UserID, change.RequestedAt.UTC()
	var pending, emailed int
	steps := []struct {
		count *int
		query string
		args  []any
	}{
		{&undone.TokensEnded, endAllTokensSQL, []any{userID}},
		{&undone.SSHKeysRevoked, revokeAccountSSHKeysSQL, []any{userID, now}},
		{&undone.ServiceAccountKeysRevoked, revokeMadeServiceAccountKeysSQL, []any{userID, now}},
		{&undone.StorageKeysRevoked, dropMadeStorageKeysSQL, []any{userID}},
		{&undone.DeployTokensRevoked, dropMadeDeployTokensSQL, []any{userID}},
		{&pending, dropRecentPendingInvitesSQL, []any{userID, since}},
		{&emailed, dropRecentEmailInvitesSQL, []any{userID, since}},
	}
	for _, step := range steps {
		counted, err := execCount(ctx, tx, step.query, step.args...)
		if err != nil {
			return nil, err
		}
		*step.count = counted
	}
	undone.InvitesDropped = pending + emailed
	removed, err := dropRecentSecondStep(ctx, tx, userID, since)
	if err != nil {
		return nil, err
	}
	undone.SecondStepRemoved = removed
	return undone, nil
}

func execCount(ctx context.Context, tx *sql.Tx, query string, args ...any) (int, error) {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	affected, err := res.RowsAffected()
	return int(affected), err
}

// dropRecentSecondStep removes a second step set up since the request, with its codes and open challenges.
func dropRecentSecondStep(ctx context.Context, tx *sql.Tx, userID string, requestedAt time.Time) (bool, error) {
	dropped, err := execCount(ctx, tx, dropRecentSecondStepSQL, userID, requestedAt.UTC())
	if err != nil || dropped == 0 {
		return false, err
	}
	for _, query := range []string{dropRecoveryCodesSQL, dropMFAChallengesSQL} {
		if _, err := tx.ExecContext(ctx, query, userID); err != nil {
			return false, err
		}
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

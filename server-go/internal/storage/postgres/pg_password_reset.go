package postgres

import (
	"context"
	"database/sql"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	// The account first, in the order a change of address and a deletion take their rows.
	lockResetAccountSQL = `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`
	// Claiming one link consumes every open link of its account.
	claimPasswordResetSQL = `UPDATE password_resets SET consumed_at = $1
		WHERE consumed_at IS NULL
		  AND user_id = (SELECT user_id FROM password_resets WHERE token_hash = $2 AND consumed_at IS NULL)
		RETURNING token_hash`
	// The link reached the account's mailbox, which proves the address.
	setResetPasswordSQL    = `UPDATE users SET password_hash = $2, email_verified_at = COALESCE(email_verified_at, $3), updated_at = $3 WHERE id = $1`
	dropPasswordlessSQL    = `DELETE FROM studio_passwordless_users WHERE user_id = $1`
	endResetCredentialsSQL = `WITH gone AS (DELETE FROM access_tokens WHERE user_id = $1 AND status = 'active' RETURNING scopes)
		SELECT count(*) FROM gone WHERE NOT ('session' = ANY (SELECT btrim(scope) FROM unnest(string_to_array(COALESCE(scopes, ''), ',')) AS scope))`
)

// ResetPasswordByLink spends a reset link and, in the same transaction, sets the
// password and ends every session and access token: all of it or none, so a
// reset that fails leaves the link usable. A second use waits for the first and
// gets ErrResetLinkSpent. It returns how many access tokens were revoked.
func (s *Store) ResetPasswordByLink(ctx context.Context, reset storage.PasswordResetByLink) (int, error) {
	var revoked int
	err := s.inTx(ctx, func(tx *sql.Tx) (err error) {
		revoked, err = resetByLink(ctx, tx, reset)
		return err
	})
	if err != nil {
		return 0, err
	}
	// A sign-in that was waiting on the account saves its session only now.
	late, err := s.endLateCredentials(context.WithoutCancel(ctx), reset.UserID)
	if err != nil {
		log.Printf("ERROR: end credentials made during the password reset of %s: %v", reset.UserID, err)
	}
	return revoked + late, nil
}

func resetByLink(ctx context.Context, tx *sql.Tx, reset storage.PasswordResetByLink) (int, error) {
	if _, err := tx.ExecContext(ctx, lockResetAccountSQL, reset.UserID); err != nil {
		return 0, err
	}
	claimed, err := claimPasswordReset(ctx, tx, reset)
	if err != nil {
		return 0, err
	}
	if !claimed {
		return 0, storage.ErrResetLinkSpent
	}
	if _, err := tx.ExecContext(ctx, setResetPasswordSQL, reset.UserID, reset.PasswordHash, reset.Now.UTC()); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, dropPasswordlessSQL, reset.UserID); err != nil {
		return 0, err
	}
	var revoked int
	err = tx.QueryRowContext(ctx, endResetCredentialsSQL, reset.UserID).Scan(&revoked)
	return revoked, err
}

func claimPasswordReset(ctx context.Context, tx *sql.Tx, reset storage.PasswordResetByLink) (bool, error) {
	rows, err := tx.QueryContext(ctx, claimPasswordResetSQL, reset.Now.UTC().Format(time.RFC3339), reset.TokenHash)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	claimed := false
	for rows.Next() {
		var consumed string
		if err := rows.Scan(&consumed); err != nil {
			return false, err
		}
		claimed = claimed || consumed == reset.TokenHash
	}
	return claimed, rows.Err()
}

func (s *Store) endLateCredentials(ctx context.Context, userID string) (int, error) {
	var revoked int
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, lockResetAccountSQL, userID); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, endResetCredentialsSQL, userID).Scan(&revoked)
	})
	return revoked, err
}

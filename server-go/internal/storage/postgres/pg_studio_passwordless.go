package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// MarkStudioPasswordless records that the account holds no password anyone
// knows (a provider sign-in made it, or its password was discarded). Call it
// after the unusable hash is stored: setting any password removes the mark.
func (s *Store) MarkStudioPasswordless(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO studio_passwordless_users (user_id) VALUES ($1) ON CONFLICT (user_id) DO NOTHING`, userID)
	return err
}

// StudioPasswordless reports whether the account is marked as having no password.
func (s *Store) StudioPasswordless(ctx context.Context, userID string) (bool, error) {
	var marked bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM studio_passwordless_users WHERE user_id = $1)`, userID).Scan(&marked)
	return marked, err
}

// DiscardUserPassword stores an unusable hash and the no-password mark in one
// transaction, so the account is never left with one and not the other.
func (s *Store) DiscardUserPassword(ctx context.Context, userID, unusableHash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var found string
	err = tx.QueryRowContext(ctx, `UPDATE users SET password_hash = $1, updated_at = $2, security_changed_at = $2, credential_generation = credential_generation + 1 WHERE id = $3 RETURNING id`,
		unusableHash, time.Now().UTC(), userID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("user %q not found", userID)
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO studio_passwordless_users (user_id) VALUES ($1) ON CONFLICT (user_id) DO NOTHING`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

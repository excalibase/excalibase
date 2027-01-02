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

func (s *Store) StudioMFA(ctx context.Context, userID string) (*domain.StudioMFA, error) {
	var m domain.StudioMFA
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id, enrolled_at, last_step, failures, locked_until FROM studio_mfa WHERE user_id = $1`, userID,
	).Scan(&m.UserID, &m.EnrolledAt, &m.LastStep, &m.Failures, &m.LockedUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *Store) BeginStudioMFA(ctx context.Context, userID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := credgen.Hold(ctx, tx, userID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO studio_mfa (user_id) VALUES ($1)
		 ON CONFLICT (user_id) DO UPDATE SET created_at = now() WHERE studio_mfa.enrolled_at IS NULL`, userID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(storage.ErrStudioMFAEnrolled, err)
	}
	return tx.Commit()
}

const (
	moveGenerationSQL  = `UPDATE users SET credential_generation = credential_generation + 1, security_changed_at = $2 WHERE id = $1`
	stampSecondStepSQL = `UPDATE users SET security_changed_at = $2 WHERE id = $1 AND EXISTS (SELECT 1 FROM studio_mfa m WHERE m.user_id = users.id AND m.enrolled_at IS NOT NULL)`
)

func (s *Store) ConfirmStudioMFA(ctx context.Context, userID string, step int64, recoveryHashes []string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// The account first and for writing: its generation moves below.
	if err := credgen.TakeTurn(ctx, tx, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, lockResetAccountSQL, userID); err != nil {
		return err
	}
	if err := credgen.Hold(ctx, tx, userID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE studio_mfa SET enrolled_at = $2, last_step = $3, failures = 0, locked_until = NULL
		 WHERE user_id = $1 AND enrolled_at IS NULL`, userID, now.UTC(), step)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(storage.ErrStudioMFANotPending, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM studio_mfa_recovery_codes WHERE user_id = $1`, userID); err != nil {
		return err
	}
	for _, hash := range recoveryHashes {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO studio_mfa_recovery_codes (user_id, code_hash) VALUES ($1, $2)`, userID, hash); err != nil {
			return err
		}
	}
	// A sign-in that found the second step off can no longer save its session.
	if _, err := tx.ExecContext(ctx, moveGenerationSQL, userID, now.UTC()); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RemoveStudioMFA(ctx context.Context, userID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// The account's row first, as every change of its sign-in takes it. A set-up never finished protected nothing.
	if _, err := tx.ExecContext(ctx, stampSecondStepSQL, userID, time.Now().UTC()); err != nil {
		return err
	}
	for _, query := range []string{
		`DELETE FROM studio_mfa_challenges WHERE user_id = $1`,
		`DELETE FROM studio_mfa_recovery_codes WHERE user_id = $1`,
		`DELETE FROM studio_mfa WHERE user_id = $1`,
	} {
		if _, err := tx.ExecContext(ctx, query, userID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) UseStudioMFAStep(ctx context.Context, userID string, step int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE studio_mfa SET last_step = $2 WHERE user_id = $1 AND last_step < $2`, userID, step)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) UseStudioRecoveryCode(ctx context.Context, userID, hash string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE studio_mfa_recovery_codes SET used_at = $3
		 WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL`, userID, hash, now.UTC())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) ReserveStudioMFAAttempt(ctx context.Context, userID string, now time.Time, maxFailures int, lockFor time.Duration) (*domain.StudioMFA, error) {
	var m domain.StudioMFA
	// One statement counts the guess and decides whether it may proceed: the row lock serialises parallel
	// calls, so no more than maxFailures of them see an unlocked factor. A lock that ran out starts a fresh count.
	err := s.db.QueryRowContext(ctx,
		`UPDATE studio_mfa SET
		   failures = CASE WHEN locked_until IS NOT NULL THEN 1 ELSE failures + 1 END,
		   locked_until = CASE WHEN (CASE WHEN locked_until IS NOT NULL THEN 1 ELSE failures + 1 END) >= $3
		                       THEN $4::timestamptz ELSE NULL END
		 WHERE user_id = $1 AND (locked_until IS NULL OR locked_until <= $2)
		 RETURNING user_id, enrolled_at, last_step, failures, locked_until`,
		userID, now.UTC(), maxFailures, now.Add(lockFor).UTC(),
	).Scan(&m.UserID, &m.EnrolledAt, &m.LastStep, &m.Failures, &m.LockedUntil)
	if err == nil {
		return &m, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	existing, err := s.StudioMFA(ctx, userID)
	if err != nil || existing == nil {
		return nil, err
	}
	return nil, storage.ErrStudioMFALocked
}

func (s *Store) ClearStudioMFAFailures(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE studio_mfa SET failures = 0, locked_until = NULL WHERE user_id = $1`, userID)
	return err
}

func (s *Store) CreateStudioMFAChallenge(ctx context.Context, tokenHash, userID string, expiresAt time.Time) error {
	// Spent and expired rows are dropped as new ones arrive; no sweeper is needed.
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM studio_mfa_challenges WHERE expires_at < now() - interval '1 hour'`); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := credgen.Hold(ctx, tx, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO studio_mfa_challenges (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
		tokenHash, userID, expiresAt.UTC()); err != nil {
		return err
	}
	return tx.Commit()
}

// DropStudioMFAChallenges ends every two-step sign-in the account has half done.
func (s *Store) DropStudioMFAChallenges(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, dropMFAChallengesSQL, userID)
	return err
}

func (s *Store) StudioMFAChallengeUser(ctx context.Context, tokenHash string, now time.Time) (string, error) {
	var userID string
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id FROM studio_mfa_challenges WHERE token_hash = $1 AND consumed_at IS NULL AND expires_at > $2`,
		tokenHash, now.UTC()).Scan(&userID)
	return userID, challengeResult(err)
}

func (s *Store) ReserveStudioMFAChallengeAttempt(ctx context.Context, tokenHash string, now time.Time, maxAttempts int) (string, error) {
	var userID string
	err := s.db.QueryRowContext(ctx,
		`UPDATE studio_mfa_challenges SET attempts = attempts + 1
		 WHERE token_hash = $1 AND consumed_at IS NULL AND expires_at > $2 AND attempts < $3 RETURNING user_id`,
		tokenHash, now.UTC(), maxAttempts).Scan(&userID)
	return userID, challengeResult(err)
}

func (s *Store) ConsumeStudioMFAChallenge(ctx context.Context, tokenHash string, now time.Time) (string, error) {
	var userID string
	err := s.db.QueryRowContext(ctx,
		`UPDATE studio_mfa_challenges SET consumed_at = $2
		 WHERE token_hash = $1 AND consumed_at IS NULL AND expires_at > $2 RETURNING user_id`,
		tokenHash, now.UTC()).Scan(&userID)
	return userID, challengeResult(err)
}

func challengeResult(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return storage.ErrStudioMFAChallengeInvalid
	}
	return err
}

func (s *Store) ReplaceStudioRecoveryCodes(ctx context.Context, userID string, recoveryHashes []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// The factor row is locked so a disable racing the swap cannot leave codes behind on an account without it.
	var enrolled bool
	err = tx.QueryRowContext(ctx, `SELECT enrolled_at IS NOT NULL FROM studio_mfa WHERE user_id = $1 FOR UPDATE`, userID).Scan(&enrolled)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !enrolled) {
		return storage.ErrStudioMFANotEnrolled
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM studio_mfa_recovery_codes WHERE user_id = $1`, userID); err != nil {
		return err
	}
	for _, hash := range recoveryHashes {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO studio_mfa_recovery_codes (user_id, code_hash) VALUES ($1, $2)`, userID, hash); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) StudioRecoveryCodesLeft(ctx context.Context, userID string) (int, error) {
	var left int
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM studio_mfa_recovery_codes WHERE user_id = $1 AND used_at IS NULL`, userID).Scan(&left)
	return left, err
}

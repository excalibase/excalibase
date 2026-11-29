package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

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
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO studio_mfa (user_id) VALUES ($1)
		 ON CONFLICT (user_id) DO UPDATE SET created_at = now() WHERE studio_mfa.enrolled_at IS NULL`, userID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(storage.ErrStudioMFAEnrolled, err)
	}
	return nil
}

func (s *Store) ConfirmStudioMFA(ctx context.Context, userID string, step int64, recoveryHashes []string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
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
	return tx.Commit()
}

func (s *Store) RemoveStudioMFA(ctx context.Context, userID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, table := range []string{"studio_mfa_challenges", "studio_mfa_recovery_codes", "studio_mfa"} {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE user_id = $1`, table), userID); err != nil {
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

func (s *Store) RecordStudioMFAFailure(ctx context.Context, userID string, now time.Time, maxFailures int, lockFor time.Duration) (*domain.StudioMFA, error) {
	var m domain.StudioMFA
	// The count restarts once a lock has run out, so a lock is a pause, not a sentence.
	err := s.db.QueryRowContext(ctx,
		`UPDATE studio_mfa SET
		   failures = CASE WHEN locked_until IS NOT NULL AND locked_until <= $2 THEN 1 ELSE failures + 1 END,
		   locked_until = CASE
		     WHEN (CASE WHEN locked_until IS NOT NULL AND locked_until <= $2 THEN 1 ELSE failures + 1 END) >= $3
		     THEN $4::timestamptz ELSE CASE WHEN locked_until IS NOT NULL AND locked_until <= $2 THEN NULL ELSE locked_until END END
		 WHERE user_id = $1
		 RETURNING user_id, enrolled_at, last_step, failures, locked_until`,
		userID, now.UTC(), maxFailures, now.Add(lockFor).UTC(),
	).Scan(&m.UserID, &m.EnrolledAt, &m.LastStep, &m.Failures, &m.LockedUntil)
	if err != nil {
		return nil, err
	}
	return &m, nil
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
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO studio_mfa_challenges (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
		tokenHash, userID, expiresAt.UTC())
	return err
}

func (s *Store) StudioMFAChallengeUser(ctx context.Context, tokenHash string, now time.Time) (string, error) {
	var userID string
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id FROM studio_mfa_challenges WHERE token_hash = $1 AND consumed_at IS NULL AND expires_at > $2`,
		tokenHash, now.UTC()).Scan(&userID)
	return userID, challengeResult(err)
}

func (s *Store) FailStudioMFAChallenge(ctx context.Context, tokenHash string, maxAttempts int) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE studio_mfa_challenges SET attempts = attempts + 1,
		   consumed_at = CASE WHEN attempts + 1 >= $2 THEN now() ELSE consumed_at END
		 WHERE token_hash = $1 AND consumed_at IS NULL`, tokenHash, maxAttempts)
	return err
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

package sshkeys

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const challengeBudgetWindow = time.Hour

const (
	countChallengesSQL = `SELECT count(*) FROM ssh_key_challenges WHERE user_id = $1 AND created_at > $2`
	insertChallengeSQL = `INSERT INTO ssh_key_challenges (challenge_hash, user_id, fingerprint_sha256, created_at, expires_at) VALUES ($1, $2, $3, $4, $5)`
	burnChallengeSQL   = `UPDATE ssh_key_challenges SET consumed_at = $3 WHERE challenge_hash = $1 AND user_id = $2 AND consumed_at IS NULL RETURNING challenge_hash, user_id, fingerprint_sha256, created_at, expires_at`
	purgeChallengesSQL = `DELETE FROM ssh_key_challenges WHERE created_at < $1`
)

// IssueChallenge counts the user's challenges of the last hour under the same
// per-user lock as key adds, so parallel requests cannot all take the last one.
// It never looks at the keys table: issuing says nothing about a key.
func (s *PostgresStore) IssueChallenge(ctx context.Context, record ChallengeRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin ssh key challenge: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, lockUserSQL, keyLockSpace, record.UserID); err != nil {
		return fmt.Errorf("lock the user's ssh key challenges: %w", err)
	}
	var lastHour int
	if err := tx.QueryRowContext(ctx, countChallengesSQL, record.UserID, record.CreatedAt.Add(-challengeBudgetWindow)).Scan(&lastHour); err != nil {
		return fmt.Errorf("count ssh key challenges: %w", err)
	}
	if lastHour >= s.limits.AddsPerHour {
		return fmt.Errorf("%w: too many keys added this hour", domain.ErrSSHKeyLimit)
	}
	if _, err := tx.ExecContext(ctx, insertChallengeSQL, record.Hash, record.UserID, record.Fingerprint, record.CreatedAt, record.ExpiresAt); err != nil {
		return fmt.Errorf("store ssh key challenge: %w", err)
	}
	return tx.Commit()
}

// BurnChallenge spends the user's own unspent challenge in one statement, so
// of any number of requests exactly one gets it. Expiry is the caller's check:
// an expired challenge is spent too.
func (s *PostgresStore) BurnChallenge(ctx context.Context, userID, hash string, now time.Time) (*ChallengeRecord, error) {
	record := &ChallengeRecord{}
	err := s.db.QueryRowContext(ctx, burnChallengeSQL, hash, userID, now).
		Scan(&record.Hash, &record.UserID, &record.Fingerprint, &record.CreatedAt, &record.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoChallenge
	}
	if err != nil {
		return nil, fmt.Errorf("burn ssh key challenge: %w", err)
	}
	record.CreatedAt, record.ExpiresAt = record.CreatedAt.UTC(), record.ExpiresAt.UTC()
	return record, nil
}

func (s *PostgresStore) PurgeChallenges(ctx context.Context, before time.Time) (int64, error) {
	result, err := s.db.ExecContext(ctx, purgeChallengesSQL, before)
	if err != nil {
		return 0, fmt.Errorf("purge ssh key challenges: %w", err)
	}
	return result.RowsAffected()
}

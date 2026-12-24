package sshkeys

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/lib/pq"
)

// keyLockSpace keeps the per-user key count apart from other advisory locks.
const keyLockSpace = 966

const uniqueViolation = "23505"

const activeFingerprintIndex = "idx_ssh_keys_active_fingerprint"

// Whole literal statements, not built from parts; each selects the columns scanKey reads, in order.
const (
	listKeysSQL  = `SELECT id, user_id, name, algorithm, public_key, fingerprint_sha256, created_at, expires_at, revoked_at, last_used_at, last_used_ip FROM ssh_keys WHERE user_id = $1 AND revoked_at IS NULL ORDER BY created_at, id`
	revokeKeySQL = `UPDATE ssh_keys SET revoked_at = $3 WHERE user_id = $1 AND id = $2 AND revoked_at IS NULL RETURNING id, user_id, name, algorithm, public_key, fingerprint_sha256, created_at, expires_at, revoked_at, last_used_at, last_used_ip`
	countKeysSQL = `SELECT count(*) FILTER (WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > $2)), count(*) FILTER (WHERE created_at > $3), count(*) FROM ssh_keys WHERE user_id = $1`
	insertKeySQL = `INSERT INTO ssh_keys (id, user_id, name, algorithm, public_key, fingerprint_sha256, created_at, expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`
	sweepKeysSQL = `UPDATE ssh_keys SET revoked_at = $1 WHERE revoked_at IS NULL AND NOT EXISTS (SELECT 1 FROM users WHERE users.id = ssh_keys.user_id)`
	purgeKeysSQL = `DELETE FROM ssh_keys WHERE revoked_at IS NOT NULL AND revoked_at < $1 AND NOT EXISTS (SELECT 1 FROM users WHERE users.id = ssh_keys.user_id)`
	lockUserSQL  = `SELECT pg_advisory_xact_lock($1, hashtext($2))`
)

// PostgresStore keeps key rows in the platform database.
type PostgresStore struct {
	db     *sql.DB
	limits domain.SSHKeyLimits
}

func NewPostgresStore(db *sql.DB, limits domain.SSHKeyLimits) *PostgresStore {
	return &PostgresStore{db: db, limits: limits}
}

type rowScanner interface{ Scan(dest ...any) error }

func scanKey(row rowScanner) (*Key, error) {
	key := &Key{}
	var expires, revoked, lastUsed sql.NullTime
	var lastIP sql.NullString
	if err := row.Scan(&key.ID, &key.UserID, &key.Name, &key.Algorithm, &key.PublicKey, &key.Fingerprint,
		&key.CreatedAt, &expires, &revoked, &lastUsed, &lastIP); err != nil {
		return nil, err
	}
	key.CreatedAt = key.CreatedAt.UTC()
	key.ExpiresAt = utcOrNil(expires)
	key.RevokedAt = utcOrNil(revoked)
	key.LastUsedAt = utcOrNil(lastUsed)
	key.LastUsedIP = lastIP.String
	return key, nil
}

func utcOrNil(at sql.NullTime) *time.Time {
	if !at.Valid {
		return nil
	}
	utc := at.Time.UTC()
	return &utc
}

// Create counts the user's keys under a per-user lock, so parallel adds cannot
// all take the last slot.
func (s *PostgresStore) Create(ctx context.Context, key *Key, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin ssh key create: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := credgen.Hold(ctx, tx, key.UserID); err != nil {
		return err
	}
	if err := s.insertKey(ctx, tx, key, now); err != nil {
		return err
	}
	return tx.Commit()
}

// insertKey inserts an active key in tx, which already holds the owner's account.
func (s *PostgresStore) insertKey(ctx context.Context, tx *sql.Tx, key *Key, now time.Time) error {
	if _, err := tx.ExecContext(ctx, lockUserSQL, keyLockSpace, key.UserID); err != nil {
		return fmt.Errorf("lock the user's ssh key count: %w", err)
	}
	var active, lastHour, total int
	if err := tx.QueryRowContext(ctx, countKeysSQL, key.UserID, now, now.Add(-time.Hour)).Scan(&active, &lastHour, &total); err != nil {
		return fmt.Errorf("count ssh keys: %w", err)
	}
	if err := s.limits.Check(active, lastHour, total); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, insertKeySQL, key.ID, key.UserID, key.Name, key.Algorithm, key.PublicKey,
		key.Fingerprint, key.CreatedAt, key.ExpiresAt); err != nil {
		return insertError(err)
	}
	return nil
}

func insertError(err error) error {
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation && pgErr.Constraint == activeFingerprintIndex {
		return ErrKeyInUse
	}
	return fmt.Errorf("create ssh key: %w", err)
}

func (s *PostgresStore) ListByUser(ctx context.Context, userID string) ([]*Key, error) {
	rows, err := s.db.QueryContext(ctx, listKeysSQL, userID)
	if err != nil {
		return nil, fmt.Errorf("list ssh keys: %w", err)
	}
	defer rows.Close()
	out := []*Key{}
	for rows.Next() {
		key, err := scanKey(rows)
		if err != nil {
			return nil, fmt.Errorf("scan ssh key: %w", err)
		}
		out = append(out, key)
	}
	return out, rows.Err()
}

func (s *PostgresStore) Revoke(ctx context.Context, userID, id string, now time.Time) (*Key, error) {
	key, err := scanKey(s.db.QueryRowContext(ctx, revokeKeySQL, userID, id, now))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("revoke ssh key: %w", err)
	}
	return key, nil
}

func (s *PostgresStore) RevokeForDeletedUsers(ctx context.Context, now time.Time) (int64, error) {
	result, err := s.db.ExecContext(ctx, sweepKeysSQL, now)
	if err != nil {
		return 0, fmt.Errorf("revoke ssh keys of deleted users: %w", err)
	}
	return result.RowsAffected()
}

func (s *PostgresStore) PurgeRevokedOfDeletedUsers(ctx context.Context, before time.Time) (int64, error) {
	result, err := s.db.ExecContext(ctx, purgeKeysSQL, before)
	if err != nil {
		return 0, fmt.Errorf("purge revoked ssh keys of deleted users: %w", err)
	}
	return result.RowsAffected()
}

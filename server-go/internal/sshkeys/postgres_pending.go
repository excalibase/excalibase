package sshkeys

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const day = 24 * time.Hour

// Whole literal statements. The two claims differ only in the stage they set
// and the notice a key must have outlived; each moves a key forward once, so
// sweeps on several replicas send one reminder. A key whose whole life is no
// longer than the notice gets none: its owner chose that expiry moments ago.
const (
	storePendingSQL = `INSERT INTO ssh_key_pending (token_hash, key_id, user_id, name, algorithm, public_key, fingerprint_sha256, key_expires_at, created_at, confirm_by) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`
	burnPendingSQL  = `UPDATE ssh_key_pending SET consumed_at = $3 WHERE token_hash = $1 AND user_id = $2 AND consumed_at IS NULL RETURNING token_hash, key_id, user_id, name, algorithm, public_key, fingerprint_sha256, key_expires_at, created_at, confirm_by`
	purgePendingSQL = `DELETE FROM ssh_key_pending WHERE created_at < $1`
	claimLastSQL    = `UPDATE ssh_keys SET expiry_reminder_stage = 2 FROM users WHERE users.id = ssh_keys.user_id AND users.active AND ssh_keys.revoked_at IS NULL AND ssh_keys.expiry_reminder_stage < 2 AND ssh_keys.expires_at > $1 AND ssh_keys.expires_at <= $2 AND ssh_keys.created_at < ssh_keys.expires_at - interval '3 days' RETURNING ssh_keys.id, ssh_keys.user_id, ssh_keys.name, ssh_keys.algorithm, ssh_keys.fingerprint_sha256, ssh_keys.expires_at, users.email`
	claimFirstSQL   = `UPDATE ssh_keys SET expiry_reminder_stage = 1 FROM users WHERE users.id = ssh_keys.user_id AND users.active AND ssh_keys.revoked_at IS NULL AND ssh_keys.expiry_reminder_stage < 1 AND ssh_keys.expires_at > $1 AND ssh_keys.expires_at <= $2 AND ssh_keys.created_at < ssh_keys.expires_at - interval '14 days' RETURNING ssh_keys.id, ssh_keys.user_id, ssh_keys.name, ssh_keys.algorithm, ssh_keys.fingerprint_sha256, ssh_keys.expires_at, users.email`
)

func (s *PostgresStore) StorePending(ctx context.Context, record PendingRecord) error {
	key := record.Key
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin pending ssh key: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := credgen.Hold(ctx, tx, key.UserID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, storePendingSQL, record.Hash, key.ID, key.UserID, key.Name, key.Algorithm, key.PublicKey,
		key.Fingerprint, key.ExpiresAt, record.CreatedAt, record.ConfirmBy); err != nil {
		return fmt.Errorf("store pending ssh key: %w", err)
	}
	return tx.Commit()
}

// ConfirmPending spends the user's own unspent link and saves its key in one
// transaction: a key that cannot be saved leaves the link usable. A second use
// waits for the first and gets ErrNoPending. A link past its time is spent and
// answers ErrCannotAdd.
func (s *PostgresStore) ConfirmPending(ctx context.Context, userID, hash string, now time.Time) (*Key, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin ssh key confirm: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := credgen.Hold(ctx, tx, userID); err != nil {
		return nil, err
	}
	record, err := burnPending(ctx, tx, userID, hash, now)
	if err != nil {
		return nil, err
	}
	if !now.Before(record.ConfirmBy) {
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("spend a late ssh key link: %w", err)
		}
		return nil, ErrCannotAdd
	}
	key := record.Key
	key.CreatedAt = now
	if err := s.insertKey(ctx, tx, &key, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit ssh key confirm: %w", err)
	}
	return &key, nil
}

func burnPending(ctx context.Context, tx *sql.Tx, userID, hash string, now time.Time) (*PendingRecord, error) {
	record := &PendingRecord{}
	var expires sql.NullTime
	err := tx.QueryRowContext(ctx, burnPendingSQL, hash, userID, now).Scan(&record.Hash, &record.Key.ID, &record.Key.UserID,
		&record.Key.Name, &record.Key.Algorithm, &record.Key.PublicKey, &record.Key.Fingerprint, &expires, &record.CreatedAt, &record.ConfirmBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoPending
	}
	if err != nil {
		return nil, fmt.Errorf("burn pending ssh key: %w", err)
	}
	record.Key.ExpiresAt = utcOrNil(expires)
	record.CreatedAt, record.ConfirmBy = record.CreatedAt.UTC(), record.ConfirmBy.UTC()
	return record, nil
}

func (s *PostgresStore) PurgePending(ctx context.Context, before time.Time) (int64, error) {
	result, err := s.db.ExecContext(ctx, purgePendingSQL, before)
	if err != nil {
		return 0, fmt.Errorf("purge pending ssh keys: %w", err)
	}
	return result.RowsAffected()
}

// ClaimExpiryReminders returns each reminder that is due and marks it sent in
// the same statement. The 3-day claim runs first, so a key already inside its
// last 3 days gets that reminder and not the 14-day one as well.
func (s *PostgresStore) ClaimExpiryReminders(ctx context.Context, now time.Time) ([]ExpiryReminder, error) {
	lastEdge := now.Add(domain.SSHKeyExpiryLastReminderDays * day)
	last, err := s.claimReminders(ctx, claimLastSQL, now, lastEdge, domain.SSHKeyExpiryLastReminderDays)
	if err != nil {
		return nil, err
	}
	first, err := s.claimReminders(ctx, claimFirstSQL, lastEdge, now.Add(domain.SSHKeyExpiryFirstReminderDays*day), domain.SSHKeyExpiryFirstReminderDays)
	if err != nil {
		return nil, err
	}
	return append(last, first...), nil
}

func (s *PostgresStore) claimReminders(ctx context.Context, statement string, after, until time.Time, days int) ([]ExpiryReminder, error) {
	rows, err := s.db.QueryContext(ctx, statement, after, until)
	if err != nil {
		return nil, fmt.Errorf("claim ssh key expiry reminders: %w", err)
	}
	defer rows.Close()
	out := []ExpiryReminder{}
	for rows.Next() {
		reminder := ExpiryReminder{DaysLeft: days}
		var expires sql.NullTime
		if err := rows.Scan(&reminder.Key.ID, &reminder.Key.UserID, &reminder.Key.Name, &reminder.Key.Algorithm,
			&reminder.Key.Fingerprint, &expires, &reminder.Email); err != nil {
			return nil, fmt.Errorf("scan ssh key expiry reminder: %w", err)
		}
		reminder.Key.ExpiresAt = utcOrNil(expires)
		out = append(out, reminder)
	}
	return out, rows.Err()
}

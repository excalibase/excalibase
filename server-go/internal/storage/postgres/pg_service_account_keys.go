package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	serviceAccountKeyColumns = `key_id, service_account_id, name, secret_hash, status, expires_at, created_by, created_at, last_used, revoked_at`

	lockAccountForKeySQL       = `SELECT disabled_at IS NOT NULL FROM service_accounts WHERE id = $1 AND org_id = $2 FOR KEY SHARE`
	countActiveAccountKeysSQL  = `SELECT count(*) FROM service_account_keys WHERE service_account_id = $1 AND status = 'active' AND expires_at > $2`
	insertServiceAccountKeySQL = `INSERT INTO service_account_keys (key_id, service_account_id, name, secret_hash, hash_alg, expires_at, created_by, created_at, root_maker) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`
	listServiceAccountKeysSQL  = `SELECT k.key_id, k.service_account_id, k.name, k.secret_hash, k.status, k.expires_at, k.created_by, k.created_at, k.last_used, k.revoked_at, (NOT COALESCE(m.active, FALSE) OR EXISTS (SELECT 1 FROM abuse_suspensions ms WHERE ms.user_id = k.created_by)) FROM service_account_keys k JOIN service_accounts a ON a.id = k.service_account_id LEFT JOIN users m ON m.id = k.created_by WHERE a.id = $1 AND a.org_id = $2 ORDER BY k.created_at, k.key_id`
	revokeServiceAccountKeySQL = `UPDATE service_account_keys k SET status = 'revoked', revoked_at = COALESCE(k.revoked_at, $4) FROM service_accounts a WHERE k.key_id = $3 AND k.service_account_id = a.id AND a.id = $1 AND a.org_id = $2`
	touchServiceAccountKeySQL  = `UPDATE service_account_keys SET last_used = $2 WHERE key_id = $1`
	findServiceAccountKeySQL   = `SELECT k.key_id, k.service_account_id, k.name, k.secret_hash, k.status, k.expires_at, k.created_by, k.created_at, k.last_used, k.revoked_at, a.org_id, a.disabled_at IS NOT NULL, (NOT COALESCE(u.active, FALSE) OR EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = o.owner_id)), (NOT COALESCE(m.active, FALSE) OR EXISTS (SELECT 1 FROM abuse_suspensions ms WHERE ms.user_id = k.created_by)) FROM service_account_keys k JOIN service_accounts a ON a.id = k.service_account_id JOIN orgs o ON o.id = a.org_id LEFT JOIN users u ON u.id = o.owner_id LEFT JOIN users m ON m.id = k.created_by WHERE k.key_id = $1`
)

// CreateServiceAccountKey stores a key's digest. The cap of MaxActiveKeysPerServiceAccount holds under
// concurrent creates: they queue on one lock per account and each counts what the one before committed. A
// revoked or expired key frees its slot.
func (s *Store) CreateServiceAccountKey(ctx context.Context, draft storage.ServiceAccountKeyDraft) (*domain.ServiceAccountKey, error) {
	var created *domain.ServiceAccountKey
	err := s.inServiceAccountTx(ctx, serviceAccountKeyLockStem+draft.ServiceAccountID, func(tx *sql.Tx) error {
		var err error
		created, err = s.createKeyIn(ctx, tx, draft)
		return err
	})
	return created, err
}

// createKeyIn checks the draft and stores the key inside tx, which holds the key lock of its account.
func (s *Store) createKeyIn(ctx context.Context, tx *sql.Tx, draft storage.ServiceAccountKeyDraft) (*domain.ServiceAccountKey, error) {
	now := time.Now().UTC()
	if !auth.ValidServiceAccountKeyID(draft.KeyID) || draft.SecretHash == "" || draft.CreatedBy == "" {
		return nil, storage.ErrServiceAccountKeyShape
	}
	if err := credgen.Hold(ctx, tx, draft.CreatedBy); err != nil {
		return nil, err
	}
	if err := storage.CheckServiceAccountKeyExpiry(now, draft.ExpiresAt); err != nil {
		return nil, err
	}
	key := &domain.ServiceAccountKey{
		KeyID: draft.KeyID, ServiceAccountID: draft.ServiceAccountID, OrgID: draft.OrgID, Name: draft.Name,
		Status: domain.TokenStatusActive, ExpiresAt: draft.ExpiresAt.UTC(), CreatedBy: draft.CreatedBy, CreatedAt: now,
	}
	if err := requireEnabledAccount(ctx, tx, draft.OrgID, draft.ServiceAccountID); err != nil {
		return nil, err
	}
	var held int
	if err := tx.QueryRowContext(ctx, countActiveAccountKeysSQL, draft.ServiceAccountID, now).Scan(&held); err != nil {
		return nil, fmt.Errorf("count service account keys: %w", err)
	}
	if held >= storage.MaxActiveKeysPerServiceAccount {
		return nil, storage.ErrServiceAccountKeyLimit
	}
	_, err := tx.ExecContext(ctx, insertServiceAccountKeySQL, key.KeyID, key.ServiceAccountID, key.Name, draft.SecretHash,
		auth.AccessKeyHashAlg, key.ExpiresAt, nullString(key.CreatedBy), now, credgen.RootMakerOf(ctx, key.CreatedBy))
	if err != nil {
		return nil, err
	}
	return key, nil
}

// requireEnabledAccount holds the account row against deletion until the key is in, and refuses an account
// that is missing, of another org, or disabled.
func requireEnabledAccount(ctx context.Context, tx *sql.Tx, orgID, accountID string) error {
	var disabled bool
	err := tx.QueryRowContext(ctx, lockAccountForKeySQL, accountID, orgID).Scan(&disabled)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return storage.ErrServiceAccountNotFound
	case err != nil:
		return err
	case disabled:
		return storage.ErrServiceAccountDisabled
	}
	return nil
}

// ListServiceAccountKeys lists an account's keys, oldest first; the digests are not part of what callers show.
func (s *Store) ListServiceAccountKeys(ctx context.Context, orgID, accountID string) ([]*domain.ServiceAccountKey, error) {
	rows, err := s.db.QueryContext(ctx, listServiceAccountKeysSQL, accountID, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []*domain.ServiceAccountKey{}
	for rows.Next() {
		var makerSuspended bool
		key, err := scanServiceAccountKey(rowWithTail{rows, []any{&makerSuspended}})
		if err != nil {
			return nil, err
		}
		key.OrgID, key.MakerSuspended = orgID, makerSuspended
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// RevokeServiceAccountKey marks the key revoked and keeps the row. Revoking twice is not an error; a key
// that is not this account's in this org is not found.
func (s *Store) RevokeServiceAccountKey(ctx context.Context, orgID, accountID, keyID string, at time.Time) error {
	result, err := s.db.ExecContext(ctx, revokeServiceAccountKeySQL, accountID, orgID, keyID, at.UTC())
	if err != nil {
		return err
	}
	if changed, _ := result.RowsAffected(); changed == 0 {
		return storage.ErrServiceAccountKeyGone
	}
	return nil
}

// FindServiceAccountKeyByID returns the key, revoked or not, with its account's and org's standing, or nil.
func (s *Store) FindServiceAccountKeyByID(ctx context.Context, keyID string) (*domain.ServiceAccountKey, error) {
	var orgID string
	var disabled, suspended, makerSuspended bool
	key, err := scanServiceAccountKey(rowWithTail{s.db.QueryRowContext(ctx, findServiceAccountKeySQL, keyID), []any{&orgID, &disabled, &suspended, &makerSuspended}})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	key.OrgID, key.AccountDisabled, key.OrgSuspended, key.MakerSuspended = orgID, disabled, suspended, makerSuspended
	return key, nil
}

// TouchServiceAccountKeyLastUsed records when the key last authenticated.
func (s *Store) TouchServiceAccountKeyLastUsed(ctx context.Context, keyID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, touchServiceAccountKeySQL, keyID, at.UTC())
	return err
}

// rowWithTail scans a row's key columns and then the extra columns a query appends.
type rowWithTail struct {
	row  pgRowScanner
	tail []any
}

func (r rowWithTail) Scan(dest ...any) error { return r.row.Scan(append(dest, r.tail...)...) }

func scanServiceAccountKey(row pgRowScanner) (*domain.ServiceAccountKey, error) {
	var key domain.ServiceAccountKey
	var createdBy sql.NullString
	var lastUsed, revokedAt sql.NullTime
	if err := row.Scan(&key.KeyID, &key.ServiceAccountID, &key.Name, &key.SecretHash, &key.Status, &key.ExpiresAt, &createdBy, &key.CreatedAt, &lastUsed, &revokedAt); err != nil {
		return nil, err
	}
	key.CreatedBy = createdBy.String
	if lastUsed.Valid {
		at := lastUsed.Time
		key.LastUsed = &at
	}
	if revokedAt.Valid {
		at := revokedAt.Time
		key.RevokedAt = &at
	}
	return &key, nil
}

var _ storage.ServiceAccountStore = (*Store)(nil)

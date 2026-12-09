package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// serviceAccountLockSpace is the advisory lock space of service account writes. It is used by no other write.
// One write takes one lock: org/<id> for creating an account, key/<id> for creating a key. Neither is held
// while taking another.
const serviceAccountLockSpace int32 = 0x7361_6163

const (
	serviceAccountColumns = `id, org_id, name, disabled_at, created_by, created_at`

	lockServiceAccountSQL     = `SELECT pg_advisory_xact_lock($1, hashtext($2))`
	countServiceAccountsSQL   = `SELECT count(*) FROM service_accounts WHERE org_id = $1`
	insertServiceAccountSQL   = `INSERT INTO service_accounts (id, org_id, name, created_by, created_at) VALUES ($1, $2, $3, $4, $5)`
	listServiceAccountsSQL    = `SELECT id, org_id, name, disabled_at, created_by, created_at FROM service_accounts WHERE org_id = $1 ORDER BY name`
	disableServiceAccountSQL  = `UPDATE service_accounts SET disabled_at = COALESCE(disabled_at, $3) WHERE id = $1 AND org_id = $2`
	deleteServiceAccountSQL   = `DELETE FROM service_accounts WHERE id = $1 AND org_id = $2`
	serviceAccountOrgLockStem = "org/"
	serviceAccountKeyLockStem = "key/"
)

// CreateServiceAccount adds an account to an org. The cap of MaxServiceAccountsPerOrg holds under concurrent
// creates: they queue on one lock per org and each counts what the one before committed.
func (s *Store) CreateServiceAccount(ctx context.Context, draft storage.ServiceAccountDraft) (*domain.ServiceAccount, error) {
	if !domain.ValidServiceAccountName(draft.Name) {
		return nil, storage.ErrServiceAccountName
	}
	account := &domain.ServiceAccount{
		ID: domain.ServiceAccountIDPrefix + auth.GenerateID(), OrgID: draft.OrgID,
		Name: draft.Name, CreatedBy: draft.CreatedBy, CreatedAt: time.Now().UTC(),
	}
	err := s.inServiceAccountTx(ctx, serviceAccountOrgLockStem+draft.OrgID, func(tx *sql.Tx) error {
		var held int
		if err := tx.QueryRowContext(ctx, countServiceAccountsSQL, draft.OrgID).Scan(&held); err != nil {
			return fmt.Errorf("count service accounts: %w", err)
		}
		if held >= storage.MaxServiceAccountsPerOrg {
			return storage.ErrServiceAccountLimit
		}
		_, err := tx.ExecContext(ctx, insertServiceAccountSQL, account.ID, account.OrgID, account.Name, nullString(draft.CreatedBy), account.CreatedAt)
		return mapServiceAccountInsertError(err)
	})
	if err != nil {
		return nil, err
	}
	return account, nil
}

func mapServiceAccountInsertError(err error) error {
	switch {
	case err == nil:
		return nil
	case isPQCode(err, uniqueViolation):
		return storage.ErrServiceAccountNameTaken
	case isPQCode(err, foreignKeyViolation):
		return storage.ErrOrgNotFound
	}
	return fmt.Errorf("insert service account: %w", err)
}

// ListServiceAccounts lists the org's accounts by name.
func (s *Store) ListServiceAccounts(ctx context.Context, orgID string) ([]*domain.ServiceAccount, error) {
	rows, err := s.db.QueryContext(ctx, listServiceAccountsSQL, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	accounts := []*domain.ServiceAccount{}
	for rows.Next() {
		account, err := scanServiceAccount(rows)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, account)
	}
	return accounts, rows.Err()
}

// DisableServiceAccount stops the account's keys from authenticating. Disabling twice keeps the first time.
func (s *Store) DisableServiceAccount(ctx context.Context, orgID, accountID string, at time.Time) error {
	result, err := s.db.ExecContext(ctx, disableServiceAccountSQL, accountID, orgID, at.UTC())
	return requireOneServiceAccount(result, err)
}

// DeleteServiceAccount removes the account and its keys.
func (s *Store) DeleteServiceAccount(ctx context.Context, orgID, accountID string) error {
	result, err := s.db.ExecContext(ctx, deleteServiceAccountSQL, accountID, orgID)
	return requireOneServiceAccount(result, err)
}

func requireOneServiceAccount(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	if changed, _ := result.RowsAffected(); changed == 0 {
		return storage.ErrServiceAccountNotFound
	}
	return nil
}

func scanServiceAccount(row pgRowScanner) (*domain.ServiceAccount, error) {
	var account domain.ServiceAccount
	var disabledAt sql.NullTime
	var createdBy sql.NullString
	if err := row.Scan(&account.ID, &account.OrgID, &account.Name, &disabledAt, &createdBy, &account.CreatedAt); err != nil {
		return nil, err
	}
	if disabledAt.Valid {
		at := disabledAt.Time
		account.DisabledAt = &at
	}
	account.CreatedBy = createdBy.String
	return &account, nil
}

// inServiceAccountTx runs work in a transaction that holds one advisory lock of the service account space.
func (s *Store) inServiceAccountTx(ctx context.Context, lockName string, work func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin service account write: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, lockServiceAccountSQL, serviceAccountLockSpace, lockName); err != nil {
		return fmt.Errorf("lock service account write: %w", err)
	}
	if err := work(tx); err != nil {
		return err
	}
	return tx.Commit()
}

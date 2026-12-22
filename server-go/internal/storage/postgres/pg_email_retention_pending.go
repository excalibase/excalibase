package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/emailhash"
)

// The rows of an account whose deletion is still pending 20 days after it was asked (EXC-1139): the purge would
// remove them, but something still blocks it.

const (
	// The lock the purge takes (accountdelete/postgres_purge.go).
	lockPendingAccountSQL = `SELECT u.email FROM account_deletions d JOIN users u ON u.id = d.user_id WHERE d.user_id = $1 AND d.status = 'pending' FOR UPDATE`
	digestTakenSQL        = `SELECT EXISTS (SELECT 1 FROM users WHERE lower(email) = $1 AND id <> $2)`
	updateUserEmailSQL    = `UPDATE users SET email = $2 WHERE id = $1`
)

// accountAddressColumns are the other columns, in rows that go with the account, that hold one of its addresses.
var accountAddressColumns = []struct{ name, read, write string }{
	{"sign-in identities",
		`SELECT email FROM studio_identities WHERE user_id = $1 AND email <> '' AND email NOT LIKE 'ehash1:%' FOR UPDATE`,
		`UPDATE studio_identities SET email = $3 WHERE user_id = $1 AND email = $2`},
	{"former addresses",
		`SELECT old_email FROM studio_email_changes WHERE user_id = $1 AND old_email NOT LIKE 'ehash1:%' FOR UPDATE`,
		`UPDATE studio_email_changes SET old_email = $3 WHERE user_id = $1 AND old_email = $2`},
	{"new addresses",
		`SELECT new_email FROM studio_email_changes WHERE user_id = $1 AND new_email NOT LIKE 'ehash1:%' FOR UPDATE`,
		`UPDATE studio_email_changes SET new_email = $3 WHERE user_id = $1 AND new_email = $2`},
}

// hashPendingAccount locks an account that was listed as pending and hashes its own rows. moved says it is not
// pending any more, so nothing of it is to be done in this pass. A purged account has no rows of its own.
func (s *Store) hashPendingAccount(ctx context.Context, tx *sql.Tx, account deletedAccount) (plain []string, moved bool, err error) {
	if !account.pending {
		return nil, false, nil
	}
	locked, err := lockPendingAccount(ctx, tx, account.userID)
	if err != nil || !locked {
		return nil, true, err
	}
	plain, err = s.hashAccountRows(ctx, tx, account.userID)
	return plain, false, err
}

// lockPendingAccount locks the account while its deletion is still pending, and says whether it is.
func lockPendingAccount(ctx context.Context, tx *sql.Tx, userID string) (bool, error) {
	var address string
	err := tx.QueryRowContext(ctx, lockPendingAccountSQL, userID).Scan(&address)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// hashAccountRows replaces the addresses in the account's own rows with their digests and returns the plain ones,
// lower-cased.
func (s *Store) hashAccountRows(ctx context.Context, tx *sql.Tx, userID string) ([]string, error) {
	found, err := s.hashUserEmail(ctx, tx, userID)
	if err != nil {
		return nil, fmt.Errorf("account row: %w", err)
	}
	for _, column := range accountAddressColumns {
		plain, err := s.hashColumn(ctx, tx, userID, column.read, func(old, hashed string) error {
			_, err := tx.ExecContext(ctx, column.write, userID, old, hashed)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf(whatFailed, column.name, err)
		}
		found = append(found, plain...)
	}
	return found, nil
}

// hashUserEmail hashes the account's own address. The address is free for a new sign-up from then on, so a second
// account of it can reach this too: its digest is kept apart by the account's id, the column being unique.
func (s *Store) hashUserEmail(ctx context.Context, tx *sql.Tx, userID string) ([]string, error) {
	var address string
	if err := tx.QueryRowContext(ctx, lockPendingAccountSQL, userID).Scan(&address); err != nil {
		return nil, err
	}
	if emailhash.IsHashed(address) {
		return nil, nil
	}
	hashed := s.emailHasher.Hash(address)
	var taken bool
	if err := tx.QueryRowContext(ctx, digestTakenSQL, hashed, userID).Scan(&taken); err != nil {
		return nil, err
	}
	if taken {
		hashed += ":" + userID
	}
	if _, err := tx.ExecContext(ctx, updateUserEmailSQL, userID, hashed); err != nil {
		return nil, err
	}
	return []string{strings.ToLower(strings.TrimSpace(address))}, nil
}

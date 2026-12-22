package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/emailhash"
)

// What a deleted account's address is made of, 20 days after the account is gone (EXC-1111d, Vietnam Decree 356
// Art 5). Its readable copies are the audit rows of the account, the credit-grant claim that stops a second
// sign-up credit, the abuse record, the mailed-link rows, the SSH session copies and the credit-notice
// recipients; each is hashed, deleted or blanked below. Sign-up rollbacks (handler/auth.go, studio_oauth.go) are
// not swept: they delete an account that never verified or earned anything, and write no deleted audit row.

// SetEmailHasher sets the key digests are made under. Without one the sweep refuses to run, and the grant check
// compares the plain address only.
func (s *Store) SetEmailHasher(hasher *emailhash.Hasher) { s.emailHasher = hasher }

// EmailRetentionReport counts what one pass did; it never holds an address.
type EmailRetentionReport struct {
	// Accounts is the deleted accounts made unreadable in this pass.
	Accounts int
	// Waiting is the accounts left for the next pass because a credit notice to the address is still unsent.
	Waiting int
}

const (
	dueAccountsSQL = `SELECT a.resource_id, MIN(a.timestamp) FROM audit_log a
		WHERE a.action = 'studio_account.deleted' AND a.resource = 'user' AND a.timestamp <= $1
		  AND NOT EXISTS (SELECT 1 FROM account_email_retention r WHERE r.user_id = a.resource_id)
		GROUP BY a.resource_id ORDER BY MIN(a.timestamp), a.resource_id LIMIT $2`
	accountAuditSQL     = `SELECT id, COALESCE(details, '') FROM audit_log WHERE resource = 'user' AND resource_id = $1 AND details LIKE '%@%' ORDER BY id FOR UPDATE`
	updateAuditSQL      = `UPDATE audit_log SET details = $2 WHERE id = $1`
	accountClaimsSQL    = `SELECT claim_value FROM credit_grant_claims WHERE claim_kind = 'email' AND user_id = $1 AND claim_value NOT LIKE 'ehash1:%' FOR UPDATE`
	moveClaimSQL        = `UPDATE credit_grant_claims SET claim_value = $3 WHERE claim_kind = 'email' AND claim_value = $2 AND user_id = $1`
	digestClaimedSQL    = `SELECT EXISTS (SELECT 1 FROM credit_grant_claims WHERE claim_kind = 'email' AND claim_value = $1)`
	accountAbuseSQL     = `SELECT email FROM abuse_suspensions WHERE user_id = $1 AND COALESCE(email, '') <> '' AND email NOT LIKE 'ehash1:%' FOR UPDATE`
	updateAbuseSQL      = `UPDATE abuse_suspensions SET email = $2 WHERE user_id = $1`
	blankSSHCopySQL     = `UPDATE ssh_tunnel_sessions SET user_email_copy = '' WHERE user_id = $1 AND user_email_copy <> ''`
	dropVerificationSQL = `DELETE FROM email_verifications WHERE user_id = $1`
	hashRecipientSQL    = `UPDATE credit_notice_deliveries d SET recipient = $2 WHERE lower(d.recipient) = $1 AND d.status NOT IN ('pending', 'sending')
		AND NOT EXISTS (SELECT 1 FROM credit_notice_deliveries o WHERE o.org_id = d.org_id AND o.event = d.event AND o.grace_start = d.grace_start AND o.recipient = $2)`
	dropSpentRecipientSQL = `DELETE FROM credit_notice_deliveries WHERE lower(recipient) = $1 AND status NOT IN ('pending', 'sending')`
	unsentRecipientSQL    = `SELECT EXISTS (SELECT 1 FROM credit_notice_deliveries WHERE lower(recipient) = ANY($1) AND status IN ('pending', 'sending'))`
	markRetainedSQL       = `INSERT INTO account_email_retention (user_id, deleted_at) VALUES ($1, $2) ON CONFLICT (user_id) DO NOTHING`
	staleVerificationsSQL = `DELETE FROM email_verifications WHERE id IN (SELECT id FROM email_verifications WHERE expires_at < $1 ORDER BY id LIMIT $2)`
)

// auditAddressKeys are the keys of an audit row's details that hold an address.
var auditAddressKeys = []string{claimKindEmail, "oldEmail", "newEmail"}

// SweepDeletedAccountEmails makes the address of every account deleted at or before cutoff unreadable, up to limit
// accounts. It is idempotent: an account is marked when done, and a pass over a marked one does nothing.
func (s *Store) SweepDeletedAccountEmails(ctx context.Context, cutoff time.Time, limit int) (EmailRetentionReport, error) {
	var report EmailRetentionReport
	if s.emailHasher == nil {
		return report, emailhash.ErrKeyMissing
	}
	due, err := s.dueAccounts(ctx, cutoff, limit)
	if err != nil {
		return report, err
	}
	for _, account := range due {
		done, err := s.makeAccountUnreadable(ctx, account.userID, account.deletedAt)
		if err != nil {
			return report, fmt.Errorf("account %s: %w", account.userID, scrubbedError{err})
		}
		if done {
			report.Accounts++
		} else {
			report.Waiting++
		}
	}
	return report, nil
}

type deletedAccount struct {
	userID    string
	deletedAt time.Time
}

func (s *Store) dueAccounts(ctx context.Context, cutoff time.Time, limit int) ([]deletedAccount, error) {
	rows, err := s.db.QueryContext(ctx, dueAccountsSQL, cutoff.UTC(), limit)
	if err != nil {
		return nil, fmt.Errorf("list deleted accounts: %w", err)
	}
	defer rows.Close()
	var due []deletedAccount
	for rows.Next() {
		var account deletedAccount
		if err := rows.Scan(&account.userID, &account.deletedAt); err != nil {
			return nil, err
		}
		due = append(due, account)
	}
	return due, rows.Err()
}

// makeAccountUnreadable does every step for one account in one transaction. It reports false, with nothing
// changed, while a credit notice to the address is unsent: the sender would need the address, so the whole account
// is tried again on the next pass.
func (s *Store) makeAccountUnreadable(ctx context.Context, userID string, deletedAt time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	addresses, err := s.hashAuditRows(ctx, tx, userID)
	if err != nil {
		return false, fmt.Errorf("audit rows: %w", err)
	}
	claimed, err := s.hashColumn(ctx, tx, userID, accountClaimsSQL, func(old, hashed string) error { return moveClaim(ctx, tx, userID, old, hashed) })
	if err != nil {
		return false, fmt.Errorf("grant claims: %w", err)
	}
	abused, err := s.hashColumn(ctx, tx, userID, accountAbuseSQL, func(_, hashed string) error {
		_, err := tx.ExecContext(ctx, updateAbuseSQL, userID, hashed)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("abuse record: %w", err)
	}
	for _, step := range []struct{ name, query string }{{"session copies", blankSSHCopySQL}, {"mailed links", dropVerificationSQL}} {
		if _, err := tx.ExecContext(ctx, step.query, userID); err != nil {
			return false, fmt.Errorf(whatFailed, step.name, err)
		}
	}
	unsent, err := s.hashRecipients(ctx, tx, append(addresses, append(claimed, abused...)...))
	if err != nil {
		return false, fmt.Errorf("notice recipients: %w", err)
	}
	if unsent {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, markRetainedSQL, userID, deletedAt.UTC()); err != nil {
		return false, fmt.Errorf("mark: %w", err)
	}
	return true, tx.Commit()
}

// hashAuditRows replaces the addresses in the account's audit details with their digests and returns the plain
// addresses it found, lower-cased.
func (s *Store) hashAuditRows(ctx context.Context, tx *sql.Tx, userID string) ([]string, error) {
	type auditRow struct {
		id      int64
		details string
	}
	rows, err := tx.QueryContext(ctx, accountAuditSQL, userID)
	if err != nil {
		return nil, err
	}
	var audit []auditRow
	for rows.Next() {
		var row auditRow
		if err := rows.Scan(&row.id, &row.details); err != nil {
			_ = rows.Close()
			return nil, err
		}
		audit = append(audit, row)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var found []string
	for _, row := range audit {
		hashed, plain, changed := hashDetails(row.details, s.emailHasher)
		if !changed {
			continue
		}
		if _, err := tx.ExecContext(ctx, updateAuditSQL, row.id, hashed); err != nil {
			return nil, err
		}
		found = append(found, plain...)
	}
	return found, nil
}

// hashDetails swaps every address in a JSON details text for its digest. Text that is not a JSON object, or holds
// no plain address, comes back unchanged.
func hashDetails(details string, hasher *emailhash.Hasher) (string, []string, bool) {
	var fields map[string]any
	if json.Unmarshal([]byte(details), &fields) != nil {
		return details, nil, false
	}
	var plain []string
	for _, key := range auditAddressKeys {
		value, ok := fields[key].(string)
		if !ok || value == "" || emailhash.IsHashed(value) {
			continue
		}
		plain = append(plain, strings.ToLower(strings.TrimSpace(value)))
		fields[key] = hasher.Hash(value)
	}
	if len(plain) == 0 {
		return details, nil, false
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return details, nil, false
	}
	return string(out), plain, true
}

// hashColumn reads the plain addresses a query selects, hands each with its digest to apply, and returns the plain ones.
func (s *Store) hashColumn(ctx context.Context, tx *sql.Tx, userID, query string, apply func(old, hashed string) error) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			_ = rows.Close()
			return nil, err
		}
		values = append(values, value)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	plain := make([]string, 0, len(values))
	for _, value := range values {
		if err := apply(value, s.emailHasher.Hash(value)); err != nil {
			return nil, err
		}
		plain = append(plain, strings.ToLower(strings.TrimSpace(value)))
	}
	return plain, nil
}

// moveClaim re-keys a claim to its digest. A digest already claimed (two claims of one address cannot both be
// kept under one key) keeps this one under the digest and the account's id: unreadable, and never matched.
func moveClaim(ctx context.Context, tx *sql.Tx, userID, plain, hashed string) error {
	var taken bool
	if err := tx.QueryRowContext(ctx, digestClaimedSQL, hashed).Scan(&taken); err != nil {
		return err
	}
	if taken {
		hashed += ":" + userID
	}
	_, err := tx.ExecContext(ctx, moveClaimSQL, userID, plain, hashed)
	return err
}

// hashRecipients hashes the finished credit-notice deliveries to the addresses, and reports whether one is unsent.
func (s *Store) hashRecipients(ctx context.Context, tx *sql.Tx, addresses []string) (bool, error) {
	unique := map[string]bool{}
	for _, address := range addresses {
		if address != "" {
			unique[address] = true
		}
	}
	list := make([]string, 0, len(unique))
	for address := range unique {
		if _, err := tx.ExecContext(ctx, hashRecipientSQL, address, s.emailHasher.Hash(address)); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, dropSpentRecipientSQL, address); err != nil {
			return false, err
		}
		list = append(list, address)
	}
	var unsent bool
	err := tx.QueryRowContext(ctx, unsentRecipientSQL, pq.Array(list)).Scan(&unsent)
	return unsent, err
}

// PurgeStaleEmailVerifications deletes up to limit mailed-link rows that expired before cutoff: a link past its
// expiry can no longer be used, so its address has no reason to stay.
func (s *Store) PurgeStaleEmailVerifications(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	result, err := s.db.ExecContext(ctx, staleVerificationsSQL, cutoff.UTC(), limit)
	if err != nil {
		return 0, fmt.Errorf("purge stale mailed links: %w", err)
	}
	return result.RowsAffected()
}

// scrubbedError is a failure with the database's own words left out: a constraint message names the row's values,
// and here a value can be an address. Only the step (already in the text) and the SQLSTATE stay.
type scrubbedError struct{ err error }

func (e scrubbedError) Error() string {
	var pqErr *pq.Error
	switch {
	case errors.As(e.err, &pqErr):
		return "database error " + string(pqErr.Code)
	case errors.Is(e.err, context.Canceled), errors.Is(e.err, context.DeadlineExceeded):
		return e.err.Error()
	}
	return "failed"
}

func (e scrubbedError) Unwrap() error { return e.err }

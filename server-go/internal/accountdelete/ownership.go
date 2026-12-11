package accountdelete

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Handing an org to another of its owners (EXC-989). An org with other
// members blocks its accountable owner's deletion until it is handed over;
// nothing is ever handed over on its own.

var (
	// ErrOrgNotFound means there is no such org.
	ErrOrgNotFound = errors.New("organization not found")
	// ErrNotAccountableOwner refuses a transfer by anyone but the org's accountable owner.
	ErrNotAccountableOwner = errors.New("only the organization's accountable owner can transfer it")
	// ErrTargetNotOwner refuses a transfer to anyone but another active Owner of the org.
	ErrTargetNotOwner = errors.New("ownership can only go to another Owner of the organization")
)

const (
	// FOR UPDATE, not NO KEY UPDATE: IAM writes hold the org row FOR KEY SHARE while they judge by its owner.
	lockOrgOwnerSQL = `SELECT name, owner_id FROM orgs WHERE id = $1 FOR UPDATE`
	targetOwnerSQL  = `SELECT u.email FROM org_members m JOIN users u ON u.id = m.user_id WHERE m.org_id = $1 AND m.user_id = $2 AND m.role = 'owner' AND u.active AND u.kind <> 'service'`
	moveOwnerSQL    = `UPDATE orgs SET owner_id = $2, updated_at = now() WHERE id = $1`
	userEmailSQL    = `SELECT email FROM users WHERE id = $1`
)

// Transfer is an org handed over.
type Transfer struct {
	OrgID     string
	OrgName   string
	FromEmail string
	ToEmail   string
}

// TransferOwnership makes another Owner of the org its accountable owner.
func (s *PostgresStore) TransferOwnership(ctx context.Context, orgID, fromUserID, toUserID string) (*Transfer, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin transfer: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	moved := &Transfer{OrgID: orgID}
	var ownerID string
	err = tx.QueryRowContext(ctx, lockOrgOwnerSQL, orgID).Scan(&moved.OrgName, &ownerID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrOrgNotFound
	case err != nil:
		return nil, fmt.Errorf("read org: %w", err)
	case ownerID != fromUserID:
		return nil, ErrNotAccountableOwner
	case toUserID == fromUserID:
		return nil, ErrTargetNotOwner
	}
	err = tx.QueryRowContext(ctx, targetOwnerSQL, orgID, toUserID).Scan(&moved.ToEmail)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTargetNotOwner
	}
	if err != nil {
		return nil, fmt.Errorf("read new owner: %w", err)
	}
	if err := tx.QueryRowContext(ctx, userEmailSQL, fromUserID).Scan(&moved.FromEmail); err != nil {
		return nil, fmt.Errorf("read old owner: %w", err)
	}
	if _, err := tx.ExecContext(ctx, moveOwnerSQL, orgID, toUserID); err != nil {
		return nil, fmt.Errorf("move owner: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit transfer: %w", err)
	}
	return moved, nil
}

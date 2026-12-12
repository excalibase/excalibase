package accountdelete

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Handing an org to another of its members (EXC-989). An org with other
// members blocks its accountable owner's deletion until it is handed over;
// nothing is ever handed over on its own. The member picked is made Owner in
// the same transaction; the old owner keeps their role until their deletion.

var (
	// ErrOrgNotFound means there is no such org.
	ErrOrgNotFound = errors.New("organization not found")
	// ErrNotAccountableOwner refuses a transfer by anyone but the org's accountable owner.
	ErrNotAccountableOwner = errors.New("only the organization's accountable owner can transfer it")
	// ErrTargetNotEligible refuses a transfer to anyone but another active, unsuspended person who is a member of the org.
	ErrTargetNotEligible = errors.New("ownership can only go to another active member of the organization")
	// errNoOwnerGrant means the store was built without the IAM write that makes the new owner an Owner.
	errNoOwnerGrant = errors.New("ownership transfer has no owner grant")
)

const (
	// FOR UPDATE, not NO KEY UPDATE: IAM writes hold the org row FOR KEY SHARE while they judge by its owner.
	lockOrgOwnerSQL = `SELECT name, owner_id FROM orgs WHERE id = $1 FOR UPDATE`
	// A member row in this org, a human account that can sign in, no suspension. FOR SHARE so a suspension waits.
	targetMemberSQL = `SELECT u.email FROM org_members m JOIN users u ON u.id = m.user_id WHERE m.org_id = $1 AND m.user_id = $2 AND u.active AND u.kind <> 'service' AND NOT EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = u.id) FOR SHARE OF u`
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

// OwnerGrant makes a member an Owner inside the transfer's transaction, through the IAM write path.
type OwnerGrant func(ctx context.Context, tx *sql.Tx, change storage.MemberChange) error

// SetOwnerGrant wires the IAM write a transfer uses; without it every transfer fails.
func (s *PostgresStore) SetOwnerGrant(grant OwnerGrant) { s.grantOwner = grant }

// TransferOwnership makes another active member of the org its accountable owner, and an Owner.
func (s *PostgresStore) TransferOwnership(ctx context.Context, orgID, fromUserID, toUserID string) (*Transfer, error) {
	if s.grantOwner == nil {
		return nil, errNoOwnerGrant
	}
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
		return nil, ErrTargetNotEligible
	}
	err = tx.QueryRowContext(ctx, targetMemberSQL, orgID, toUserID).Scan(&moved.ToEmail)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTargetNotEligible
	}
	if err != nil {
		return nil, fmt.Errorf("read new owner: %w", err)
	}
	if err := s.grantOwner(ctx, tx, storage.MemberChange{OrgID: orgID, ActorID: fromUserID, UserID: toUserID}); err != nil {
		return nil, grantRefusal(err)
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

// grantRefusal turns the IAM write's refusals into the transfer's: a caller who no longer acts as an Owner is
// not the one who may hand the org over, and someone who holds no member row is not a member.
func grantRefusal(err error) error {
	switch {
	case errors.Is(err, storage.ErrOwnerOnly), errors.Is(err, storage.ErrActorNotAllowed):
		return ErrNotAccountableOwner
	case errors.Is(err, storage.ErrOrgMemberNotFound), errors.Is(err, storage.ErrUserNotFound):
		return ErrTargetNotEligible
	default:
		return fmt.Errorf("make the new owner an Owner: %w", err)
	}
}

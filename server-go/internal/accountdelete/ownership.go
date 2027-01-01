package accountdelete

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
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
	// The same lock, before the caller's row, when the caller is the accountable owner: a deletion of the account locks in this order.
	lockCallersOrgSQL = `SELECT 1 FROM orgs WHERE id = $1 AND owner_id = $2 FOR UPDATE`
	// A member row in this org, a human account that can sign in, no suspension. FOR SHARE so a suspension waits.
	targetMemberSQL   = `SELECT u.email FROM org_members m JOIN users u ON u.id = m.user_id WHERE m.org_id = $1 AND m.user_id = $2 AND u.active AND u.kind <> 'service' AND NOT EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = u.id) FOR SHARE OF u`
	moveOwnerSQL      = `UPDATE orgs SET owner_id = $2, updated_at = now() WHERE id = $1`
	userEmailSQL      = `SELECT email FROM users WHERE id = $1`
	generationSQL     = `SELECT credential_generation FROM users WHERE id = $1 FOR SHARE`
	securityChangeSQL = `SELECT security_changed_at FROM users WHERE id = $1`
	recordTransferSQL = `INSERT INTO org_ownership_transfers (org_id, from_user_id, transferred_at) VALUES ($1, $2, $3)`
)

// OwnershipHeldError refuses a transfer soon after the account's password, address or second step changed.
type OwnershipHeldError struct{ Until time.Time }

func (e *OwnershipHeldError) Error() string {
	return "ownership is held until " + e.Until.UTC().Format(time.RFC3339) + " after a change of the account's sign-in"
}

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

// errNoMembers means the store was built without the membership reads a staff hand over judges with.
var errNoMembers = errors.New("hand over has no membership reads")

// SetMembers wires the membership reads a staff hand over uses; without it every one fails.
func (s *PostgresStore) SetMembers(members membership.RunnerSource) { s.members = members }

// TransferOwnership makes another active member of the org its accountable owner, and an Owner.
func (s *PostgresStore) TransferOwnership(ctx context.Context, orgID, fromUserID, toUserID string) (*Transfer, error) {
	return s.transfer(ctx, transfer{orgID: orgID, from: fromUserID, to: toUserID, caller: fromUserID})
}

// transfer is one hand over, whoever asks for it: the owner, or staff for a stuck deletion (EXC-1324).
type transfer struct {
	orgID, from, to string
	// caller is whose sign-in is held while it happens.
	caller string
	// forOwner runs the Owner grant as the old owner when somebody else asks.
	forOwner bool
	// also is what one way in adds, run with the org locked and before the owner moves.
	also func(context.Context, *sql.Tx) error
}

func (s *PostgresStore) transfer(ctx context.Context, t transfer) (*Transfer, error) {
	if s.grantOwner == nil {
		return nil, errNoOwnerGrant
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin transfer: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, lockCallersOrgSQL, t.orgID, t.caller); err != nil {
		return nil, fmt.Errorf("hold the caller's org: %w", err)
	}
	// Then the caller's row, before every check, as in every write of access: a change of their sign-in waits or is seen below.
	if err := credgen.Hold(ctx, tx, t.caller); err != nil {
		return nil, fmt.Errorf("hold the caller: %w", err)
	}
	moved, err := judgeTransfer(ctx, tx, t)
	if err != nil {
		return nil, err
	}
	if t.also != nil {
		if err := t.also(ctx, tx); err != nil {
			return nil, err
		}
	}
	if err := s.moveOwner(ctx, tx, t, moved); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit transfer: %w", err)
	}
	return moved, nil
}

// judgeTransfer locks the org and refuses what no hand over may do.
func judgeTransfer(ctx context.Context, tx *sql.Tx, t transfer) (*Transfer, error) {
	moved := &Transfer{OrgID: t.orgID}
	var ownerID string
	err := tx.QueryRowContext(ctx, lockOrgOwnerSQL, t.orgID).Scan(&moved.OrgName, &ownerID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrOrgNotFound
	case err != nil:
		return nil, fmt.Errorf("read org: %w", err)
	case ownerID != t.from:
		return nil, ErrNotAccountableOwner
	case t.to == t.from:
		return nil, ErrTargetNotEligible
	}
	if err := refuseHeldOwnership(ctx, tx, t.from, time.Now()); err != nil {
		return nil, err
	}
	err = tx.QueryRowContext(ctx, targetMemberSQL, t.orgID, t.to).Scan(&moved.ToEmail)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTargetNotEligible
	}
	if err != nil {
		return nil, fmt.Errorf("read new owner: %w", err)
	}
	return moved, nil
}

func (s *PostgresStore) moveOwner(ctx context.Context, tx *sql.Tx, t transfer, moved *Transfer) error {
	grantCtx := ctx
	if t.forOwner {
		var err error
		if grantCtx, err = asOldOwner(ctx, tx, t.from); err != nil {
			return err
		}
	}
	if err := s.grantOwner(grantCtx, tx, storage.MemberChange{OrgID: t.orgID, ActorID: t.from, UserID: t.to}); err != nil {
		return grantRefusal(err)
	}
	if err := tx.QueryRowContext(ctx, userEmailSQL, t.from).Scan(&moved.FromEmail); err != nil {
		return fmt.Errorf("read old owner: %w", err)
	}
	if _, err := tx.ExecContext(ctx, moveOwnerSQL, t.orgID, t.to); err != nil {
		return fmt.Errorf("move owner: %w", err)
	}
	if _, err := tx.ExecContext(ctx, recordTransferSQL, t.orgID, t.from, time.Now().UTC()); err != nil {
		return fmt.Errorf("record transfer: %w", err)
	}
	return nil
}

// asOldOwner stamps the request with the old owner's credential generation, held until the transaction ends: the
// Owner grant runs as them, while the caller who asked was held before.
func asOldOwner(ctx context.Context, tx *sql.Tx, userID string) (context.Context, error) {
	var generation int64
	if err := tx.QueryRowContext(ctx, generationSQL, userID).Scan(&generation); err != nil {
		return nil, fmt.Errorf("read the old owner's sign-in: %w", err)
	}
	return credgen.With(ctx, userID, generation), nil
}

func refuseHeldOwnership(ctx context.Context, tx *sql.Tx, userID string, now time.Time) error {
	var changedAt sql.NullTime
	if err := tx.QueryRowContext(ctx, securityChangeSQL, userID).Scan(&changedAt); err != nil {
		return fmt.Errorf("read the account's last security change: %w", err)
	}
	if until := changedAt.Time.Add(domain.OwnershipHold); changedAt.Valid && now.Before(until) {
		return &OwnershipHeldError{Until: until}
	}
	return nil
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

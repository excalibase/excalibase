package postgres

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	policyHoldersSQL = `SELECT DISTINCT user_id FROM iam_attachments WHERE custom_policy_id = $1 AND org_id = $2 ORDER BY user_id`
	editAttempts     = 5
)

// errHoldersMoved means someone attached the policy between the read of its holders and the lock on it.
var errHoldersMoved = errors.New("the holders of the policy changed during the edit, try again")

// EditPolicy writes the next version. Whether a policy bears a deny is fixed at creation: an edit that
// would change it never moves a person between holding a membership row and holding attachments only.
// A policy that reaches owner level before or after the edit, or that anyone reaching owner level holds, is for an Owner.
func (s *Store) EditPolicy(ctx context.Context, change storage.PolicyChange, document []byte) (*storage.IAMPolicy, error) {
	for range editAttempts {
		edited, err := s.editPolicyOnce(ctx, change, document)
		if !errors.Is(err, errHoldersMoved) {
			return edited, err
		}
	}
	return nil, errHoldersMoved
}

// editPolicyOnce locks the holders' people before the policy row, in the one key order of every IAM write, so an
// attach to a holder that would make them owner-level waits for this edit or is seen by it. Attaching the policy to
// a new person needs a share lock on the row, which the edit's lock refuses until it ends; a holder who appeared
// between the read and that lock is caught by reading again, and the edit starts over.
func (s *Store) editPolicyOnce(ctx context.Context, change storage.PolicyChange, document []byte) (*storage.IAMPolicy, error) {
	var edited *storage.IAMPolicy
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		seen, err := policyHolders(ctx, tx, change)
		if err != nil {
			return err
		}
		locked, err := lockForChange(ctx, tx, changeScope{orgID: change.OrgID, actorID: change.ActorID, orgLockSQL: lockOrgSQL, alsoPeople: seen})
		if err != nil {
			return err
		}
		if !locked.actor.mayWritePolicies() {
			return storage.ErrActorNotAllowed
		}
		edit, encoded, err := lockPolicyToEdit(ctx, tx, change, document)
		if err != nil {
			return err
		}
		edit.seen = seen
		if err := refuseEdit(ctx, tx, locked, edit); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, updatePolicySQL, encoded, change.PolicyID, change.OrgID); err != nil {
			return err
		}
		edited, err = scanPolicy(tx.QueryRowContext(ctx, getPolicySQL, change.PolicyID, change.OrgID))
		return err
	})
	return edited, err
}

// policyEdit is an edit under the policy's row lock: the stored form, the edited form, and the holders read before the lock.
type policyEdit struct {
	change storage.PolicyChange
	before *iam.Policy
	after  *iam.Policy
	seen   []string
}

func lockPolicyToEdit(ctx context.Context, tx *sql.Tx, change storage.PolicyChange, document []byte) (policyEdit, []byte, error) {
	edit := policyEdit{change: change}
	var version int
	var hasDeny bool
	var stored string
	if err := tx.QueryRowContext(ctx, lockPolicyForEditSQL, change.PolicyID, change.OrgID).Scan(&version, &hasDeny, &stored); err != nil {
		return edit, nil, notFoundAs(err, storage.ErrPolicyNotFound)
	}
	after, encoded, err := compileDraft(change.PolicyID, version+1, document)
	if err != nil {
		return edit, nil, err
	}
	if after.DenyBearing() != hasDeny {
		return edit, nil, storage.ErrPolicyDenyFlagChanged
	}
	edit.after = after
	edit.before, err = compileStored(change.PolicyID, version, []byte(stored))
	return edit, encoded, err
}

func policyHolders(ctx context.Context, tx *sql.Tx, change storage.PolicyChange) ([]string, error) {
	rows, err := tx.QueryContext(ctx, policyHoldersSQL, change.PolicyID, change.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var holders []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		holders = append(holders, id)
	}
	return holders, rows.Err()
}

// refuseEdit is refusePolicyWrite for an edit: owner-level reach before or after, or in anyone who holds the
// policy, is for an Owner. Holders are judged as a detach judges them, by what they hold now.
func refuseEdit(ctx context.Context, tx *sql.Tx, locked lockedChange, edit policyEdit) error {
	touchesOwner := edit.before.ReachesOwner() || edit.after.ReachesOwner()
	if !touchesOwner && !locked.actor.isOwner() {
		var err error
		if touchesOwner, err = holderReachesOwner(ctx, tx, edit, locked.roles); err != nil {
			return err
		}
	}
	return refusePolicyWrite(locked.actor, touchesOwner)
}

// holderReachesOwner reads the policy's holders again, after the policy lock, and applies the rule of a detach to each.
func holderReachesOwner(ctx context.Context, tx *sql.Tx, edit policyEdit, roles map[string]string) (bool, error) {
	change := edit.change
	holders, err := policyHolders(ctx, tx, change)
	if err != nil {
		return false, err
	}
	for _, id := range holders {
		if !slices.Contains(edit.seen, id) {
			return false, errHoldersMoved
		}
		have, err := loadHeld(ctx, tx, storage.MemberChange{OrgID: change.OrgID, UserID: id}, roles[id])
		if err != nil {
			return false, err
		}
		if reachesOwner(have.access, have.policies) {
			return true, nil
		}
	}
	return false, nil
}

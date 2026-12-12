package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	policyHoldersSQL  = `SELECT DISTINCT user_id FROM iam_attachments WHERE custom_policy_id = $1 AND org_id = $2 ORDER BY user_id`
	accountHoldersSQL = `SELECT DISTINCT service_account_id FROM iam_service_account_attachments WHERE custom_policy_id = $1 AND org_id = $2
		ORDER BY service_account_id`
	editAttempts = 5

	// The guard of migration 000180 lets only a policy edit that has judged its service account holders through.
	policyEditOnSQL  = `SET LOCAL excalibase.iam_policy_edit = 'on'`
	policyEditOffSQL = `SET LOCAL excalibase.iam_policy_edit = 'off'`
)

// errHoldersMoved means someone attached the policy between the read of its holders and the lock on it.
var errHoldersMoved = fmt.Errorf("%w: the holders of the policy changed during the edit, try again", storage.ErrMembershipRaced)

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

// afterEditHoldersRead is a seam for tests to interleave a write between the read of the holders and the locks.
var afterEditHoldersRead = func() {
	// no-op outside tests
}

// editPolicyOnce locks the holders' people before the policy row, in the one key order of every IAM write, so an
// attach to a holder that would make them owner-level waits for this edit or is seen by it. Attaching the policy to
// a new person needs a share lock on the row, which the edit's lock refuses until it ends; a holder who appeared
// between the read and that lock is caught by reading again, and the edit starts over.
func (s *Store) editPolicyOnce(ctx context.Context, change storage.PolicyChange, document []byte) (*storage.IAMPolicy, error) {
	var edited *storage.IAMPolicy
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		seen, err := holdersOf(ctx, tx, change)
		if err != nil {
			return err
		}
		afterEditHoldersRead()
		makers, err := accountKeyMakers(ctx, tx, seen.accounts)
		if err != nil {
			return err
		}
		locked, err := lockForChange(ctx, tx, changeScope{orgID: change.OrgID, actorID: change.ActorID, orgLockSQL: lockOrgSQL,
			alsoPeople: append(slices.Clone(seen.people), makers...)})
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
		edit.seen, edit.seenMakers = seen, makers
		if err := refuseEdit(ctx, tx, locked, edit); err != nil {
			return err
		}
		if err := updateJudgedPolicy(ctx, tx, change, encoded); err != nil {
			return err
		}
		if err := recordChangeMade(ctx, tx, changeMade{orgID: change.OrgID, kind: domain.AccessChangePolicyEdit, subjectID: change.PolicyID, by: change.ActorID}); err != nil {
			return err
		}
		if err := revokeKeysBeyondMakers(ctx, tx, change.OrgID, seen.people); err != nil {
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
	seen   holders
	// seenMakers are who made the live keys of the accounts that hold the policy, read before the locks.
	seenMakers []string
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

// updateJudgedPolicy writes the new document with the guard's marker on for that one statement.
func updateJudgedPolicy(ctx context.Context, tx *sql.Tx, change storage.PolicyChange, encoded []byte) error {
	if _, err := tx.ExecContext(ctx, policyEditOnSQL); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, updatePolicySQL, encoded, change.PolicyID, change.OrgID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, policyEditOffSQL)
	return err
}

// holders are who holds a policy: people by user id and service accounts by account id.
type holders struct{ people, accounts []string }

func holdersOf(ctx context.Context, tx *sql.Tx, change storage.PolicyChange) (holders, error) {
	var found holders
	var err error
	if found.people, err = holderIDs(ctx, tx, policyHoldersSQL, change); err != nil {
		return found, err
	}
	found.accounts, err = holderIDs(ctx, tx, accountHoldersSQL, change)
	return found, err
}

func holderIDs(ctx context.Context, tx *sql.Tx, query string, change storage.PolicyChange) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, change.PolicyID, change.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// refuseEdit is refusePolicyWrite for an edit, after refuseHeldDenyEdit: owner-level reach before or after, or in
// anyone who holds the policy, is for an Owner. Holders are judged as a detach judges them, by what they hold now.
func refuseEdit(ctx context.Context, tx *sql.Tx, locked lockedChange, edit policyEdit) error {
	if err := refuseMovedHolders(ctx, tx, edit); err != nil {
		return err
	}
	if err := refuseHeldDenyEdit(ctx, tx, locked.actor, edit); err != nil {
		return err
	}
	touchesOwner := edit.before.ReachesOwner() || edit.after.ReachesOwner()
	if !touchesOwner && !locked.actor.isOwner() {
		var err error
		if touchesOwner, err = holderReachesOwner(ctx, tx, edit, locked.roles); err != nil {
			return err
		}
	}
	if err := refusePolicyWrite(locked.actor, touchesOwner); err != nil {
		return err
	}
	if err := locked.actor.refuseBeyond(edit.after, iam.ScopeAll, edit.change.PolicyID); err != nil {
		return err
	}
	return refuseEditBeyondKeyMakers(ctx, tx, locked, edit)
}

// refuseMovedHolders reads the holders again under the policy lock, whoever the actor is: a holder who appeared since
// the first read was not locked or judged, so the edit starts over with them.
func refuseMovedHolders(ctx context.Context, tx *sql.Tx, edit policyEdit) error {
	now, err := holdersOf(ctx, tx, edit.change)
	if err != nil {
		return err
	}
	if !subset(now.people, edit.seen.people) || !subset(now.accounts, edit.seen.accounts) {
		return errHoldersMoved
	}
	return nil
}

// refuseHeldDenyEdit is for an Owner: any edit of a policy with a deny that someone holds. An edit that points the
// deny at nothing lifts it as surely as a detach does, and whether a deny still restricts anything is not judged.
func refuseHeldDenyEdit(ctx context.Context, tx *sql.Tx, actor actorState, edit policyEdit) error {
	if actor.isOwner() || !edit.before.DenyBearing() {
		return nil
	}
	now, err := holdersOf(ctx, tx, edit.change)
	if err != nil {
		return err
	}
	if !subset(now.people, edit.seen.people) || !subset(now.accounts, edit.seen.accounts) {
		return errHoldersMoved
	}
	if len(now.people)+len(now.accounts) > 0 {
		return storage.ErrOwnerOnly
	}
	return nil
}

// holderReachesOwner reads the policy's holders again, after the policy lock, and applies the rule of a detach to each.
func holderReachesOwner(ctx context.Context, tx *sql.Tx, edit policyEdit, roles map[string]string) (bool, error) {
	change := edit.change
	now, err := holdersOf(ctx, tx, change)
	if err != nil {
		return false, err
	}
	if !subset(now.people, edit.seen.people) || !subset(now.accounts, edit.seen.accounts) {
		return false, errHoldersMoved
	}
	for _, id := range now.people {
		have, err := loadHeld(ctx, tx, storage.MemberChange{OrgID: change.OrgID, UserID: id}, roles[id])
		if err != nil {
			return false, err
		}
		if reachesOwner(have.access, have.policies) {
			return true, nil
		}
	}
	for _, id := range now.accounts {
		state, err := loadAccountState(ctx, tx, change.OrgID, id)
		if err != nil {
			return false, err
		}
		if reachesOwner(state.held, state.policies) {
			return true, nil
		}
	}
	return false, nil
}

func subset(found, seen []string) bool {
	for _, id := range found {
		if !slices.Contains(seen, id) {
			return false
		}
	}
	return true
}

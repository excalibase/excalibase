package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// liveKeyMakersSQL is who made the account's keys that still work. A key with no maker on record (its maker's
// account was deleted) has nobody to be judged by.
const liveKeyMakersSQL = `SELECT DISTINCT created_by FROM service_account_keys
	WHERE service_account_id = $1 AND status = 'active' AND expires_at > now() AND created_by IS NOT NULL
	ORDER BY created_by`

// errKeyMakersMoved means a key of a new maker was made between the read of the makers and the locks.
var errKeyMakersMoved = fmt.Errorf("%w: the keys of the account changed during the change, try again", storage.ErrMembershipRaced)

// makersToJudge is the makers an attach is judged against; a detach only takes away, so it has none.
func makersToJudge(ctx context.Context, tx *sql.Tx, accountID string, detaching bool) ([]string, error) {
	if detaching {
		return nil, nil
	}
	return liveKeyMakers(ctx, tx, accountID)
}

func liveKeyMakers(ctx context.Context, tx *sql.Tx, accountID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, liveKeyMakersSQL, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var makers []string
	for rows.Next() {
		var maker string
		if err := rows.Scan(&maker); err != nil {
			return nil, err
		}
		makers = append(makers, maker)
	}
	return makers, rows.Err()
}

// refuseBeyondKeyMakers is the rule that a key never acts with more than its maker could give: a key made
// under the account's old state is judged against its new state too. Every maker of a live key must hold what
// the account would hold, so an attach beyond one of them waits until that key is revoked. The makers are read
// again under the locks, and a maker who is no longer a member holds nothing.
func refuseBeyondKeyMakers(ctx context.Context, tx *sql.Tx, locked lockedChange, change storage.ServiceAccountPolicyChange,
	seen []string, want accountState, detaching bool) error {
	if detaching {
		return nil
	}
	now, err := liveKeyMakers(ctx, tx, change.ServiceAccountID)
	if err != nil {
		return err
	}
	if !subset(now, seen) {
		return errKeyMakersMoved
	}
	return refuseMakersBeyond(ctx, tx, locked, change.OrgID, change.ServiceAccountID, want)
}

// accountKeyMakers is who made the live keys of the accounts, without repeats.
func accountKeyMakers(ctx context.Context, tx *sql.Tx, accounts []string) ([]string, error) {
	var all []string
	for _, id := range accounts {
		makers, err := liveKeyMakers(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		all = append(all, makers...)
	}
	return distinctPeople(all...), nil
}

// refuseEditBeyondKeyMakers judges an edit as an attach is judged: each account that holds the policy would hold
// its new form, and every maker of a live key of it must hold what the account would then hold.
func refuseEditBeyondKeyMakers(ctx context.Context, tx *sql.Tx, locked lockedChange, edit policyEdit) error {
	now, err := holdersOf(ctx, tx, edit.change)
	if err != nil {
		return err
	}
	makers, err := accountKeyMakers(ctx, tx, now.accounts)
	if err != nil {
		return err
	}
	if !subset(makers, edit.seenMakers) {
		return errHoldersMoved
	}
	for _, accountID := range now.accounts {
		state, err := loadAccountState(ctx, tx, edit.change.OrgID, accountID)
		if err != nil {
			return err
		}
		state.policies[edit.change.PolicyID] = edit.after
		if err := refuseMakersBeyond(ctx, tx, locked, edit.change.OrgID, accountID, state); err != nil {
			return err
		}
	}
	return nil
}

// refuseMakersBeyond refuses a state of the account that one maker of its live keys does not hold.
func refuseMakersBeyond(ctx context.Context, tx *sql.Tx, locked lockedChange, orgID, accountID string, state accountState) error {
	makers, err := liveKeyMakers(ctx, tx, accountID)
	if err != nil {
		return err
	}
	for _, maker := range makers {
		holder, err := loadActor(ctx, tx, orgID, maker, locked.roles[maker])
		if err != nil {
			return err
		}
		if err := refuseBeyondReach(holder, state); err != nil {
			return err
		}
	}
	return nil
}

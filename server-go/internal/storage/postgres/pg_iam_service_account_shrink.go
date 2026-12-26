package postgres

import (
	"context"
	"database/sql"
	"errors"
)

const makerAccountsSQL = `SELECT DISTINCT k.service_account_id FROM service_account_keys k JOIN service_accounts a ON a.id = k.service_account_id
	WHERE a.org_id = $1 AND k.created_by = $2 AND k.status = 'active' ORDER BY k.service_account_id`

const makerRoleSQL = `SELECT role FROM org_members WHERE org_id = $1 AND user_id = $2`

const revokeMakerKeysSQL = `UPDATE service_account_keys SET status = 'revoked', revoked_at = COALESCE(revoked_at, now())
	WHERE service_account_id = $1 AND created_by = $2 AND status = 'active'`

// revokeKeysBeyondMakers is the other half of "a key never acts with more than its maker holds": when what a
// person holds shrinks, the keys they made for an account that now holds more than they do are revoked, and the
// invites they may no longer send are ended, in the transaction of the change. It reads each maker as the transaction has them now, so call it after the write, with
// the makers' locks held.
func revokeKeysBeyondMakers(ctx context.Context, tx *sql.Tx, orgID string, makers []string) error {
	for _, maker := range distinctPeople(makers...) {
		if err := endInvitesBeyondSender(ctx, tx, orgID, maker); err != nil {
			return err
		}
		if err := revokeKeysBeyondMaker(ctx, tx, orgID, maker); err != nil {
			return err
		}
	}
	return nil
}

func revokeKeysBeyondMaker(ctx context.Context, tx *sql.Tx, orgID, maker string) error {
	accounts, err := makerAccounts(ctx, tx, orgID, maker)
	if err != nil || len(accounts) == 0 {
		return err
	}
	role, err := makerRole(ctx, tx, orgID, maker)
	if err != nil {
		return err
	}
	holder, err := loadActor(ctx, tx, orgID, maker, role)
	if err != nil {
		return err
	}
	for _, accountID := range accounts {
		if err := revokeIfBeyond(ctx, tx, orgID, accountID, maker, holder); err != nil {
			return err
		}
	}
	return nil
}

func revokeIfBeyond(ctx context.Context, tx *sql.Tx, orgID, accountID, maker string, holder actorState) error {
	state, err := loadAccountState(ctx, tx, orgID, accountID)
	if err != nil {
		return err
	}
	if refuseBeyondReach(holder, state) == nil {
		return nil
	}
	_, err = tx.ExecContext(ctx, revokeMakerKeysSQL, accountID, maker)
	return err
}

func makerAccounts(ctx context.Context, tx *sql.Tx, orgID, maker string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, makerAccountsSQL, orgID, maker)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var accounts []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		accounts = append(accounts, id)
	}
	return accounts, rows.Err()
}

// makerRole is the role of the person's member row now, "" when they have none.
func makerRole(ctx context.Context, tx *sql.Tx, orgID, maker string) (string, error) {
	var role string
	err := tx.QueryRowContext(ctx, makerRoleSQL, orgID, maker).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return role, err
}

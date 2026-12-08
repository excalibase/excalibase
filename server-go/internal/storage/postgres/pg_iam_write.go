package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	updateRoleSQL  = `UPDATE org_members SET role = $1 WHERE org_id = $2 AND user_id = $3`
	insertRowSQL   = `INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, $3)`
	deleteRowSQL   = `DELETE FROM org_members WHERE org_id = $1 AND user_id = $2`
	wipeSQL        = `DELETE FROM iam_attachments WHERE org_id = $1 AND user_id = $2`
	insertGrantSQL = `INSERT INTO iam_attachments (org_id, user_id, managed_policy, custom_policy_id, scope, source)
		VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), $5, 'iam')`
	deleteGrantSQL = `DELETE FROM iam_attachments WHERE org_id = $1 AND user_id = $2 AND source = 'iam'
		AND COALESCE(managed_policy, custom_policy_id) = $3 AND scope = $4`

	// The marker lives for this transaction only (SET LOCAL), and is switched off again as soon as the
	// row has moved, so no later statement of the transaction sees it either.
	rowMoveOnSQL  = `SET LOCAL excalibase.iam_row_move = 'on'`
	rowMoveOffSQL = `SET LOCAL excalibase.iam_row_move = 'off'`
)

// writeAccess makes the database hold `want` for the person. Whether they keep a member row follows
// the rollback table: a role and no deny keeps one; anything else is attachments only. A change
// between the two is one transaction, and a person who still holds something carries the row-move marker so
// the row's triggers do not clear what is kept. A removal carries none.
func writeAccess(ctx context.Context, tx *sql.Tx, who storage.MemberChange, have held, want access) error {
	stored := have.stored
	switch hasRow, wantsRow := have.rowRole != "", want.keepsRow(); {
	case hasRow && wantsRow:
		if have.rowRole != want.role {
			if _, err := tx.ExecContext(ctx, updateRoleSQL, want.role, who.OrgID, who.UserID); err != nil {
				return err
			}
		}
	case hasRow:
		if err := moveRow(ctx, tx, want.holdsAnything(), deleteRowSQL, who.OrgID, who.UserID); err != nil {
			return err
		}
		stored = map[grantKey]bool{}
	case wantsRow:
		if err := moveRow(ctx, tx, true, insertRowSQL, who.OrgID, who.UserID, want.role); err != nil {
			return storageErrorOfRowInsert(err)
		}
	}
	if !want.holdsAnything() {
		_, err := tx.ExecContext(ctx, wipeSQL, who.OrgID, who.UserID)
		return err
	}
	return syncGrants(ctx, tx, who, stored, want.storedRows(want.keepsRow()))
}

// moveRow runs one statement on org_members, under the marker when the person keeps attachments.
func moveRow(ctx context.Context, tx *sql.Tx, marked bool, query string, args ...any) error {
	if marked {
		if _, err := tx.ExecContext(ctx, rowMoveOnSQL); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return err
	}
	if marked {
		_, err := tx.ExecContext(ctx, rowMoveOffSQL)
		return err
	}
	return nil
}

// syncGrants turns the person's stored `iam` rows into `target`.
func syncGrants(ctx context.Context, tx *sql.Tx, who storage.MemberChange, stored, target map[grantKey]bool) error {
	for key := range stored {
		if _, keep := target[key]; !keep {
			if _, err := tx.ExecContext(ctx, deleteGrantSQL, who.OrgID, who.UserID, policyOf(key), key.scope); err != nil {
				return fmt.Errorf("detach: %w", err)
			}
		}
	}
	for key := range target {
		if _, have := stored[key]; !have {
			if _, err := tx.ExecContext(ctx, insertGrantSQL, who.OrgID, who.UserID, key.managed, key.custom, key.scope); err != nil {
				return fmt.Errorf("attach: %w", err)
			}
		}
	}
	return nil
}

func policyOf(key grantKey) string {
	if key.managed != "" {
		return key.managed
	}
	return key.custom
}

// A clash on the member row means someone made the person a member between our lock and our insert.
func storageErrorOfRowInsert(err error) error {
	if isUniqueViolation(err) {
		return storage.ErrMembershipRaced
	}
	return err
}

package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// DisableServiceAccount stops the account's keys from authenticating: see storage.ServiceAccountStore.
func (s *Store) DisableServiceAccount(ctx context.Context, orgID, accountID, actorID string, at time.Time) error {
	return s.setAccountDisabledAt(ctx, orgID, accountID, actorID, disableServiceAccountSQL, at.UTC())
}

// EnableServiceAccount lets the account's keys authenticate again: see storage.ServiceAccountStore.
func (s *Store) EnableServiceAccount(ctx context.Context, orgID, accountID, actorID string) error {
	return s.setAccountDisabledAt(ctx, orgID, accountID, actorID, enableServiceAccountSQL, nil)
}

// setAccountDisabledAt takes the locks of every IAM write (the account among them, so a delete of it waits),
// refuses an actor without iam:UpdateMember as they hold it now or without reach over the account, and runs the update, in one transaction.
func (s *Store) setAccountDisabledAt(ctx context.Context, orgID, accountID, actorID, query string, at any) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		locked, err := lockForChange(ctx, tx, changeScope{orgID: orgID, actorID: actorID, orgLockSQL: lockOrgSQL, accountID: accountID})
		if err != nil {
			return err
		}
		if !locked.actor.may(authz.IAMUpdateMember) {
			return storage.ErrActorNotAllowed
		}
		if err := refuseWithoutReach(ctx, tx, locked.actor, orgID, accountID); err != nil {
			return err
		}
		args := []any{accountID, orgID}
		kind := domain.AccessChangeServiceAccountEnabled
		if at != nil {
			args, kind = append(args, at), domain.AccessChangeServiceAccountDisabled
		}
		result, err := tx.ExecContext(ctx, query, args...)
		if err := requireOneServiceAccount(result, err); err != nil {
			return err
		}
		return recordChangeMade(ctx, tx, changeMade{orgID: orgID, kind: kind, subjectID: accountID, by: actorID})
	})
}

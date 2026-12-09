package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.ServiceAccountActing = (*Store)(nil)

// CreateServiceAccountKeyAs: see storage.ServiceAccountActing. The key is made under the locks of every IAM write,
// so what the account holds cannot grow between the check and the insert.
func (s *Store) CreateServiceAccountKeyAs(ctx context.Context, actorID string, draft storage.ServiceAccountKeyDraft) (*domain.ServiceAccountKey, error) {
	var created *domain.ServiceAccountKey
	draft.CreatedBy = actorID
	err := s.actOnAccount(ctx, draft.OrgID, draft.ServiceAccountID, actorID, authz.IAMCreateServiceAccountKey, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, lockServiceAccountSQL, serviceAccountLockSpace, serviceAccountKeyLockStem+draft.ServiceAccountID); err != nil {
			return fmt.Errorf("lock service account key write: %w", err)
		}
		var err error
		created, err = s.createKeyIn(ctx, tx, draft)
		return err
	})
	return created, err
}

// RevokeServiceAccountKeyAs: see storage.ServiceAccountActing.
func (s *Store) RevokeServiceAccountKeyAs(ctx context.Context, actorID, orgID, accountID, keyID string, at time.Time) error {
	return s.actOnAccount(ctx, orgID, accountID, actorID, authz.IAMRevokeServiceAccountKey, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, revokeServiceAccountKeySQL, accountID, orgID, keyID, at.UTC())
		if err != nil {
			return err
		}
		if changed, _ := result.RowsAffected(); changed == 0 {
			return storage.ErrServiceAccountKeyGone
		}
		return nil
	})
}

// DeleteServiceAccountAs: see storage.ServiceAccountActing.
func (s *Store) DeleteServiceAccountAs(ctx context.Context, actorID, orgID, accountID string) error {
	return s.actOnAccount(ctx, orgID, accountID, actorID, authz.IAMDeleteServiceAccount, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, deleteServiceAccountSQL, accountID, orgID)
		return requireOneServiceAccount(result, err)
	})
}

// actOnAccount takes the locks of every IAM write with the account among them, refuses an actor without the
// action as they hold it now or without reach over the account, and runs work, in one transaction.
func (s *Store) actOnAccount(ctx context.Context, orgID, accountID, actorID string, needs authz.Action, work func(tx *sql.Tx) error) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		locked, err := lockForChange(ctx, tx, changeScope{orgID: orgID, actorID: actorID, orgLockSQL: lockOrgSQL, accountID: accountID})
		if err != nil {
			return err
		}
		if !locked.actor.may(needs) {
			return storage.ErrActorNotAllowed
		}
		if err := refuseWithoutReach(ctx, tx, locked.actor, orgID, accountID); err != nil {
			return err
		}
		return work(tx)
	})
}

// refuseWithoutReach is the rule that nobody acts for an account who could not give it what it holds: a key lets its
// holder act as the account, so the actor must hold everything the account holds, and an account at owner level is
// for an Owner.
func refuseWithoutReach(ctx context.Context, tx *sql.Tx, actor actorState, orgID, accountID string) error {
	if actor.isOwner() {
		return nil
	}
	state, err := loadAccountState(ctx, tx, orgID, accountID)
	if err != nil {
		return err
	}
	return refuseBeyondReach(actor, state)
}

// refuseBeyondReach refuses a person who does not hold everything the account holds, and any non-Owner when the
// account is at owner level.
func refuseBeyondReach(person actorState, state accountState) error {
	if person.isOwner() {
		return nil
	}
	if reachesOwner(state.held, state.policies) {
		return storage.ErrOwnerOnly
	}
	for key := range state.held.grants {
		if err := person.refuseBeyond(accountPolicy(key, state.policies), key.scope, ""); err != nil {
			return err
		}
	}
	return nil
}

func accountPolicy(key grantKey, custom map[string]*iam.Policy) *iam.Policy {
	if key.managed != "" {
		policy, _ := iam.ManagedByID(key.managed)
		return policy
	}
	return custom[key.custom]
}

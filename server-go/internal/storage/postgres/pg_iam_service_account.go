package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.ServiceAccountPolicyStore = (*Store)(nil)

const (
	insertAccountGrantSQL = `INSERT INTO iam_service_account_attachments (org_id, service_account_id, managed_policy, custom_policy_id, scope)
		VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), $5)`
	deleteAccountGrantSQL = `DELETE FROM iam_service_account_attachments WHERE org_id = $1 AND service_account_id = $2
		AND COALESCE(managed_policy, custom_policy_id) = $3 AND scope = $4`
	loadAccountAttachmentsSQL = `SELECT 'iam', COALESCE(a.managed_policy, ''), COALESCE(a.custom_policy_id, ''), a.scope, COALESCE(p.has_deny, false),
		COALESCE(p.version, 0), COALESCE(p.document::text, '')
	FROM iam_service_account_attachments a
	LEFT JOIN iam_policies p ON p.id = a.custom_policy_id AND p.org_id = a.org_id
	WHERE a.org_id = $1 AND a.service_account_id = $2
	ORDER BY a.id`
)

// accountState is a service account as the database has it, read under the locks: what it holds and the
// compiled custom policies among it.
type accountState struct {
	held     access
	policies map[string]*iam.Policy
}

// AttachServiceAccountPolicy: see storage.ServiceAccountPolicyStore. Like a person, an account holds at most
// one org-wide managed policy, and attaching a second replaces the first.
func (s *Store) AttachServiceAccountPolicy(ctx context.Context, change storage.ServiceAccountPolicyChange) error {
	key, err := accountGrantKey(change)
	if err != nil {
		return err
	}
	return s.changeAccount(ctx, change, false, func(have access, policyDenies bool) (access, error) {
		want := have.clone()
		if _, held := want.grants[key]; held {
			return want, storage.ErrAttachmentExists
		}
		dropOrgWideManaged(want.grants, key)
		want.grants[key] = policyDenies
		if want.count() > storage.MaxAttachmentsPerPerson {
			return want, storage.ErrAttachmentLimit
		}
		return want, nil
	})
}

// dropOrgWideManaged removes the org-wide managed policy an account holds when key is another one.
func dropOrgWideManaged(grants map[grantKey]bool, key grantKey) {
	if key.managed == "" || key.scope != iam.ScopeAll {
		return
	}
	for other := range grants {
		if other.managed != "" && other.scope == iam.ScopeAll {
			delete(grants, other)
		}
	}
}

// DetachServiceAccountPolicy: see storage.ServiceAccountPolicyStore.
func (s *Store) DetachServiceAccountPolicy(ctx context.Context, change storage.ServiceAccountPolicyChange) error {
	key, err := accountGrantKey(change)
	if err != nil {
		return err
	}
	return s.changeAccount(ctx, change, true, func(have access, _ bool) (access, error) {
		want := have.clone()
		if _, found := want.grants[key]; !found {
			return want, storage.ErrAttachmentNotFound
		}
		delete(want.grants, key)
		return want, nil
	})
}

func accountGrantKey(change storage.ServiceAccountPolicyChange) (grantKey, error) {
	return grantKeyOf(storage.AttachmentChange{Policy: change.Policy, Scope: change.Scope})
}

// changeAccount runs one change of an account's attachments. An attach is judged against the makers of the
// account's live keys too, so it starts over when a key of a new maker appeared while it waited for the locks.
func (s *Store) changeAccount(ctx context.Context, change storage.ServiceAccountPolicyChange, detaching bool,
	derive func(have access, policyDenies bool) (access, error)) error {
	for range editAttempts {
		err := s.changeAccountOnce(ctx, change, detaching, derive)
		if !errors.Is(err, errKeyMakersMoved) {
			return err
		}
	}
	return errKeyMakersMoved
}

// changeAccountOnce takes the locks of lockForChange with the account and its key makers among them, then reads
// what the account holds and what the actor holds now, refuses an actor without the right, derives the new
// state, keeps owner-level power for an Owner and writes, in one transaction.
func (s *Store) changeAccountOnce(ctx context.Context, change storage.ServiceAccountPolicyChange, detaching bool,
	derive func(have access, policyDenies bool) (access, error)) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		makers, err := makersToJudge(ctx, tx, change.ServiceAccountID, detaching)
		if err != nil {
			return err
		}
		locked, err := lockForChange(ctx, tx, changeScope{orgID: change.OrgID, actorID: change.ActorID, orgLockSQL: lockOrgSQL,
			accountID: change.ServiceAccountID, alsoPeople: makers})
		if err != nil {
			return err
		}
		if !locked.actor.may(authz.IAMUpdateMember) {
			return storage.ErrActorNotAllowed
		}
		state, attaching, err := loadAccountChange(ctx, tx, change, detaching)
		if err != nil {
			return err
		}
		want, err := derive(state.held, attaching.denies)
		if err != nil {
			return err
		}
		if err := refuseAccountChange(locked, change, state, attaching, want, detaching); err != nil {
			return err
		}
		if err := refuseBeyondKeyMakers(ctx, tx, locked, change, makers, accountState{held: want, policies: state.policies}, detaching); err != nil {
			return err
		}
		return syncAccountGrants(ctx, tx, change, state.held.grants, want.grants)
	})
}

// loadAccountChange share-locks the policy an attach names and reads what the account holds, the policy among it.
func loadAccountChange(ctx context.Context, tx *sql.Tx, change storage.ServiceAccountPolicyChange, detaching bool) (accountState, lockedPolicy, error) {
	ref := lockedRef(change.Policy)
	if detaching {
		ref = nil
	}
	attaching, err := lockPolicy(ctx, tx, principalChange{who: storage.MemberChange{OrgID: change.OrgID}, policy: ref})
	if err != nil {
		return accountState{}, attaching, err
	}
	state, err := loadAccountState(ctx, tx, change.OrgID, change.ServiceAccountID)
	if err != nil {
		return state, attaching, err
	}
	if attaching.policy != nil {
		state.policies[change.Policy.CustomID] = attaching.policy
	}
	return state, attaching, nil
}

// refuseAccountChange applies the owner-level rule and the rule on the policy the change names.
func refuseAccountChange(locked lockedChange, change storage.ServiceAccountPolicyChange, state accountState, attaching lockedPolicy,
	want access, detaching bool) error {
	if err := refuseOwnerLevel(locked, state, want); err != nil {
		return err
	}
	return refuseAccountGrant(locked.actor, change, state, attaching, detaching)
}

// refuseOwnerLevel keeps owner-level power, held before or granted after, for an Owner.
func refuseOwnerLevel(locked lockedChange, state accountState, want access) error {
	touchesOwner := reachesOwner(state.held, state.policies) || reachesOwner(want, state.policies)
	if touchesOwner && !locked.actor.isOwner() {
		return storage.ErrOwnerOnly
	}
	return nil
}

// refuseAccountGrant is the rule on the policy a change names, as for a person: an actor gives or takes away only
// what they hold, and a deny on an account is lifted by an Owner.
func refuseAccountGrant(actor actorState, change storage.ServiceAccountPolicyChange, state accountState, attaching lockedPolicy, detaching bool) error {
	given := attaching.policy
	if given == nil {
		given = policyNamed(change.Policy, state.policies)
	}
	if given == nil {
		return storage.ErrPolicyNotFound
	}
	return refuseGiven(actor, given, change.Scope, detaching, false)
}

func loadAccountState(ctx context.Context, tx *sql.Tx, orgID, accountID string) (accountState, error) {
	state := accountState{held: access{grants: map[grantKey]bool{}}, policies: map[string]*iam.Policy{}}
	rows, err := queryAttachmentRows(ctx, tx, loadAccountAttachmentsSQL, orgID, accountID)
	if err != nil {
		return state, err
	}
	for _, row := range rows {
		state.held.grants[row.key] = row.denies
		if row.key.custom != "" {
			state.policies[row.key.custom] = row.policy
		}
	}
	return state, nil
}

// syncAccountGrants turns the account's stored rows into `target`: detaches first, so a replaced org-wide role
// never sits beside its successor.
func syncAccountGrants(ctx context.Context, tx *sql.Tx, change storage.ServiceAccountPolicyChange, stored, target map[grantKey]bool) error {
	for key := range stored {
		if _, keep := target[key]; !keep {
			if _, err := tx.ExecContext(ctx, deleteAccountGrantSQL, change.OrgID, change.ServiceAccountID, policyOf(key), key.scope); err != nil {
				return fmt.Errorf("detach: %w", err)
			}
		}
	}
	for key := range target {
		if _, have := stored[key]; !have {
			if _, err := tx.ExecContext(ctx, insertAccountGrantSQL, change.OrgID, change.ServiceAccountID, key.managed, key.custom, key.scope); err != nil {
				return fmt.Errorf("attach: %w", err)
			}
		}
	}
	return nil
}

package postgres

import (
	"context"
	"database/sql"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// principalChange is one write to one person: the policy it names, if any, and how it turns what the
// person holds into what they should hold.
type principalChange struct {
	who    storage.MemberChange
	policy *storage.PolicyRef
	// needs is the catalogue action the actor must hold, as of now.
	needs authz.Action
	// scope and detaching say how a named policy is given or taken: the actor must hold what they give or take away.
	named     *storage.PolicyRef
	scope     string
	detaching bool
	// removing takes the person out with everything they hold.
	removing bool
	// role is the org role a role change gives: the actor must hold what it allows.
	role   string
	derive func(have held, policyDenies bool) (access, error)
}

// AttachPolicy: see storage.IAMStore. A managed policy org-wide is a role change.
func (s *Store) AttachPolicy(ctx context.Context, change storage.AttachmentChange) error {
	key, err := grantKeyOf(change)
	if err != nil {
		return err
	}
	return s.changePrincipal(ctx, principalChange{who: change.MemberChange, policy: lockedRef(change.Policy), needs: authz.IAMUpdateMember,
		named: &change.Policy, scope: change.Scope,
		derive: func(have held, policyDenies bool) (access, error) {
			if have.rowRole == "" && len(have.stored) == 0 {
				return have.access, storage.ErrOrgMemberNotFound
			}
			want := have.access.clone()
			if key.managed != "" && key.scope == iam.ScopeAll {
				if want.role == roleOfManaged(key.managed) {
					return want, storage.ErrAttachmentExists
				}
				want.role = roleOfManaged(key.managed)
			} else {
				if _, held := want.grants[key]; held {
					return want, storage.ErrAttachmentExists
				}
				want.grants[key] = policyDenies
			}
			if want.count() > storage.MaxAttachmentsPerPerson {
				return want, storage.ErrAttachmentLimit
			}
			return want, nil
		}})
}

// DetachPolicy: see storage.IAMStore.
func (s *Store) DetachPolicy(ctx context.Context, change storage.AttachmentChange) error {
	key, err := grantKeyOf(change)
	if err != nil {
		return err
	}
	return s.changePrincipal(ctx, principalChange{who: change.MemberChange, needs: authz.IAMUpdateMember,
		named: &change.Policy, scope: change.Scope, detaching: true,
		derive: func(have held, _ bool) (access, error) {
			want := have.access.clone()
			if key.managed != "" && key.scope == iam.ScopeAll {
				if want.role == "" || want.role != roleOfManaged(key.managed) {
					return want, storage.ErrAttachmentNotFound
				}
				want.role = ""
				return want, nil
			}
			if _, found := want.grants[key]; !found {
				return want, storage.ErrAttachmentNotFound
			}
			delete(want.grants, key)
			return want, nil
		}})
}

// ChangePrincipalRole: see storage.IAMStore.
func (s *Store) ChangePrincipalRole(ctx context.Context, change storage.MemberChange, role string) error {
	if !validRole(role) {
		return storage.ErrRoleInvalid
	}
	return s.changePrincipal(ctx, principalChange{who: change, needs: authz.IAMUpdateMember, role: role,
		derive: func(have held, _ bool) (access, error) {
			if have.access.role == "" {
				return have.access, storage.ErrOrgMemberNotFound
			}
			want := have.access.clone()
			want.role = role
			return want, nil
		}})
}

// RemovePrincipal: see storage.IAMStore.
func (s *Store) RemovePrincipal(ctx context.Context, change storage.MemberChange) error {
	return s.changePrincipal(ctx, principalChange{who: change, needs: authz.IAMRemoveMember, removing: true,
		derive: func(have held, _ bool) (access, error) {
			if have.rowRole == "" && len(have.stored) == 0 {
				return have.access, storage.ErrOrgMemberNotFound
			}
			return access{grants: map[grantKey]bool{}}, nil
		}})
}

// changePrincipal takes the locks of lockForChange, then reads what the person holds and what the actor
// holds now (new statements, after the locks, so a writer that held them first is seen), refuses an actor
// without the right, derives the new state, checks the owner rules and writes, in one transaction.
func (s *Store) changePrincipal(ctx context.Context, change principalChange) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return changePrincipalInTx(ctx, tx, change) })
}

func changePrincipalInTx(ctx context.Context, tx *sql.Tx, change principalChange) error {
	locked, err := lockForChange(ctx, tx, changeScope{orgID: change.who.OrgID, actorID: change.who.ActorID,
		targetID: change.who.UserID, orgLockSQL: lockOrgSQL})
	if err != nil {
		return err
	}
	// Giving up what one holds oneself needs no right over members.
	if leaving := change.removing && change.who.ActorID == change.who.UserID; !leaving && !locked.actor.may(change.needs) {
		return storage.ErrActorNotAllowed
	}
	if err := applyPrincipalChange(ctx, tx, change, locked); err != nil {
		return err
	}
	return revokeKeysBeyondMakers(ctx, tx, change.who.OrgID, []string{change.who.UserID})
}

// applyPrincipalChange reads what the person holds under the locks, derives the new state, refuses what the owner
// rules and the actor's rights forbid, and writes it.
func applyPrincipalChange(ctx context.Context, tx *sql.Tx, change principalChange, locked lockedChange) error {
	attaching, err := lockPolicy(ctx, tx, change)
	if err != nil {
		return err
	}
	have, err := loadHeld(ctx, tx, change.who, locked.roles[change.who.UserID])
	if err != nil {
		return err
	}
	// Someone who holds nothing is no member, which derive says.
	if have.rowRole != "" || len(have.stored) > 0 {
		if err := storage.SeenRoleRefusal(have.rowRole, managedIDOf(have.access.role), change.who.SeenRole); err != nil {
			return err
		}
	}
	if attaching.policy != nil {
		have.policies[change.policy.CustomID] = attaching.policy
	}
	want, err := change.derive(have, attaching.denies)
	if err != nil {
		return err
	}
	if err := refuseChange(locked.roles, change.who, locked.accountableID, have, want); err != nil {
		return err
	}
	if err := refuseGrant(locked.actor, change, have, attaching); err != nil {
		return err
	}
	if err := writeAccess(ctx, tx, change.who, have, want); err != nil {
		return err
	}
	return recordAccessChange(ctx, tx, change.who, have.access)
}

// refuseGrant is the rule on the policy a change names. Taking away a deny that applies to the actor is refused,
// taking one from anyone else is for an Owner, and so is giving or taking away what the actor does not hold. A role
// change gives what its role allows. A removal takes denies away too, so one of a person who holds any is for an Owner.
// Another change that names no policy is judged by the owner rules alone.
func refuseGrant(actor actorState, change principalChange, have held, attaching lockedPolicy) error {
	if change.removing && denyNeedsOwner(actor, have.access.bearsDeny()) {
		return storage.ErrDeniedRemoval
	}
	if change.role != "" {
		return actor.refuseRole(change.role)
	}
	if change.named == nil {
		return nil
	}
	given := attaching.policy
	if given == nil {
		given = policyNamed(*change.named, have.policies)
	}
	if given == nil {
		return storage.ErrPolicyNotFound
	}
	ownDeny := change.detaching && change.who.UserID == change.who.ActorID && given.DenyBearing()
	return refuseGiven(actor, given, change.scope, change.detaching, ownDeny)
}

// refuseGiven is the rule on one policy being given or taken: taking away a deny from oneself is refused, taking
// one from anyone else is for an Owner, and so is giving or taking away what the actor does not hold.
func refuseGiven(actor actorState, given *iam.Policy, scope string, detaching, ownDeny bool) error {
	if ownDeny {
		return storage.ErrDenyOwnRemoval
	}
	if detaching && denyNeedsOwner(actor, given.DenyBearing()) {
		return storage.ErrOwnerOnly
	}
	return actor.refuseBeyond(given, scope, "")
}

// denyNeedsOwner is the one rule on taking a deny away, by a detach or with the person who holds it.
func denyNeedsOwner(actor actorState, bearsDeny bool) bool { return bearsDeny && !actor.isOwner() }

// policyNamed is the policy a reference names: a built-in one, or a custom one the person holds.
func policyNamed(ref storage.PolicyRef, held map[string]*iam.Policy) *iam.Policy {
	if ref.Managed != "" {
		policy, _ := iam.ManagedByID(ref.Managed)
		return policy
	}
	return held[ref.CustomID]
}

// lockedPolicy is a custom policy share-locked against a delete: whether it bears a deny, and its form.
type lockedPolicy struct {
	denies bool
	policy *iam.Policy
}

// lockPolicy share-locks a custom policy so a delete waits for this change.
func lockPolicy(ctx context.Context, tx *sql.Tx, change principalChange) (lockedPolicy, error) {
	if change.policy == nil {
		return lockedPolicy{}, nil
	}
	var locked lockedPolicy
	var version int
	var document string
	err := tx.QueryRowContext(ctx, lockPolicySQL, change.policy.CustomID, change.who.OrgID).Scan(&locked.denies, &version, &document)
	if err != nil {
		return locked, notFoundAs(err, storage.ErrPolicyNotFound)
	}
	locked.policy, err = compileStored(change.policy.CustomID, version, []byte(document))
	return locked, err
}

// lockedRef is the policy a change must lock: managed policies are code, with no row.
func lockedRef(ref storage.PolicyRef) *storage.PolicyRef {
	if ref.CustomID == "" {
		return nil
	}
	return &ref
}

// grantKeyOf checks a change names exactly one real policy and a scope that exists, and spells it as the
// unique index does.
func grantKeyOf(change storage.AttachmentChange) (grantKey, error) {
	if change.Scope != iam.ScopeAll && !validProjectScope(change.Scope) {
		return grantKey{}, storage.ErrScopeInvalid
	}
	ref := change.Policy
	if (ref.Managed == "") == (ref.CustomID == "") || (ref.Managed != "" && !iam.IsManagedID(ref.Managed)) {
		return grantKey{}, storage.ErrPolicyNotFound
	}
	return grantKey{managed: ref.Managed, custom: ref.CustomID, scope: change.Scope}, nil
}

func validProjectScope(scope string) bool {
	project, isProject := strings.CutPrefix(scope, iam.ProjectScope(""))
	return isProject && !strings.Contains(project, "/") && iam.ValidResource(project)
}

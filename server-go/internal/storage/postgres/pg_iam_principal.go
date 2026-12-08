package postgres

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// iamPersonLockSpace keys the advisory lock that serialises writes to one person's attachments, which
// have no member row to lock when the person holds a deny or no org-wide role.
const iamPersonLockSpace int32 = 0x6961_6d70

const (
	lockOrgSQL    = `SELECT owner_id FROM orgs WHERE id = $1 FOR KEY SHARE`
	lockUserSQL   = `SELECT 1 FROM users WHERE id = $1 FOR KEY SHARE`
	lockPersonSQL = `SELECT pg_advisory_xact_lock($1, hashtext($2))`
	lockPolicySQL = `SELECT has_deny FROM iam_policies WHERE id = $1 AND org_id = $2 FOR KEY SHARE`
)

// principalChange is one write to one person: the policy it names, if any, and how it turns what the
// person holds into what they should hold.
type principalChange struct {
	who    storage.MemberChange
	policy *storage.PolicyRef
	derive func(have held, policyDenies bool) (access, error)
}

// AttachPolicy: see storage.IAMStore. A managed policy org-wide is a role change.
func (s *Store) AttachPolicy(ctx context.Context, change storage.AttachmentChange) error {
	key, err := grantKeyOf(change)
	if err != nil {
		return err
	}
	return s.changePrincipal(ctx, principalChange{who: change.MemberChange, policy: lockedRef(change.Policy),
		derive: func(have held, policyDenies bool) (access, error) {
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
	return s.changePrincipal(ctx, principalChange{who: change.MemberChange,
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
	return s.changePrincipal(ctx, principalChange{who: change,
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
	return s.changePrincipal(ctx, principalChange{who: change,
		derive: func(have held, _ bool) (access, error) {
			if have.rowRole == "" && len(have.stored) == 0 {
				return have.access, storage.ErrOrgMemberNotFound
			}
			return access{grants: map[grantKey]bool{}}, nil
		}})
}

// changePrincipal takes the locks in one fixed order, and every writer of these rows follows it so none
// waits in a cycle: the org and the user (key share, so a delete of either waits for this), the person's
// advisory lock, the owners and the member row in user id order, then the policy. It reads what the
// person holds, derives the new state, checks the owner rules and writes, in one transaction.
func (s *Store) changePrincipal(ctx context.Context, change principalChange) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		accountableID, err := lockParents(ctx, tx, change.who)
		if err != nil {
			return err
		}
		roles, err := lockOwnersAndMember(ctx, tx, change.who)
		if err != nil {
			return err
		}
		denies, err := lockPolicy(ctx, tx, change)
		if err != nil {
			return err
		}
		have, err := loadHeld(ctx, tx, change.who, roles[change.who.UserID])
		if err != nil {
			return err
		}
		want, err := change.derive(have, denies)
		if err != nil {
			return err
		}
		if err := refuseChange(roles, change.who, accountableID, have, want); err != nil {
			return err
		}
		return writeAccess(ctx, tx, change.who, have, want)
	})
}

func lockParents(ctx context.Context, tx *sql.Tx, who storage.MemberChange) (string, error) {
	var accountableID string
	if err := tx.QueryRowContext(ctx, lockOrgSQL, who.OrgID).Scan(&accountableID); err != nil {
		return "", notFoundAs(err, storage.ErrOrgNotFound)
	}
	var present int
	if err := tx.QueryRowContext(ctx, lockUserSQL, who.UserID).Scan(&present); err != nil {
		return "", notFoundAs(err, storage.ErrUserNotFound)
	}
	if _, err := tx.ExecContext(ctx, lockPersonSQL, iamPersonLockSpace, who.OrgID+"/"+who.UserID); err != nil {
		return "", err
	}
	return accountableID, nil
}

// lockPolicy share-locks a custom policy so a delete waits for this change, and says whether it bears a deny.
func lockPolicy(ctx context.Context, tx *sql.Tx, change principalChange) (bool, error) {
	if change.policy == nil {
		return false, nil
	}
	var denies bool
	err := tx.QueryRowContext(ctx, lockPolicySQL, change.policy.CustomID, change.who.OrgID).Scan(&denies)
	return denies, notFoundAs(err, storage.ErrPolicyNotFound)
}

func notFoundAs(err, replacement error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return replacement
	}
	return err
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

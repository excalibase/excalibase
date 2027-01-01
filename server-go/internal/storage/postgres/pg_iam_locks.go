package postgres

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sort"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// iamPersonLockSpace keys the advisory lock that serialises writes to one person's attachments, which
// have no member row to lock when the person holds a deny or no org-wide role. Migration 000178 takes the
// same lock before it lets a member row be inserted; a test pins the two together.
const iamPersonLockSpace int32 = 0x6961_6d70

const (
	lockOrgSQL       = `SELECT owner_id FROM orgs WHERE id = $1 FOR KEY SHARE`
	lockUserSQL      = `SELECT 1 FROM users WHERE id = $1 FOR KEY SHARE`
	personLockKeySQL = `SELECT hashtext($1)`
	lockPersonSQL    = `SELECT pg_advisory_xact_lock($1, hashtext($2))`
	lockAccountSQL   = `SELECT 1 FROM service_accounts WHERE id = $1 AND org_id = $2 FOR KEY SHARE`
	lockPolicySQL    = `SELECT has_deny, version, document FROM iam_policies WHERE id = $1 AND org_id = $2 FOR KEY SHARE`
)

// changeScope is whom a write touches: the org, the person acting, and the person changed (none for a
// policy write). orgLockSQL says how hard the org row is held.
type changeScope struct {
	orgID, actorID, targetID, orgLockSQL string
	// alsoPeople are further people whose state the write reads, locked in the same key order as the rest.
	alsoPeople []string
	// accountID is the service account a write changes: it must exist in the org.
	accountID string
}

// lockedChange is what the locks protect: who answers for the org, the owners' and the people's member
// roles, and the acting person as of now.
type lockedChange struct {
	accountableID string
	roles         map[string]string
	actor         actorState
}

// lockForChange takes the locks of every IAM write in one fixed order, so none waits in a cycle: the
// org first when the actor is its accountable owner (holdActorIn), the actor's credential generation, the org, the users (key share, so a delete of any waits for this), the service account being changed (key
// share, so its delete waits too), the advisory locks of the actor and the
// target in key order, then every owner row and the actor's and target's rows in user id order. A writer
// of a member row takes the same advisory lock in a trigger, before it inserts.
//
// changeOrgMember (a role change or removal) takes the same advisory locks before its owner and member rows,
// because the commit-time key check of 000188 takes the person's advisory lock again after the row is deleted.
// A write that reaches org_members or iam_attachments outside the store takes the member row first, so
// nothing it does at commit may take the advisory lock afterwards: a trigger that did would wait on a store
// write holding the lock and waiting on that row. The mirror trigger therefore rewrites a person's mirror row
// in place on a role change (000192), so the commit-time key check of 000188 does not run for it.
//
// A credential made by one account for another (a policy key rotated by an admin for a service account) holds
// the accounts that act for the owner (credgen.HoldCallers) before the person's advisory lock, then the owner's
// row after it: the undo of an acting account write-locks that account's row and then takes the advisory lock
// of each member it added, so a path that took the advisory lock first would wait on it in a cycle.
func lockForChange(ctx context.Context, tx *sql.Tx, scope changeScope) (lockedChange, error) {
	var locked lockedChange
	ownersOrgSQL := holdOwnersOrgSQL
	if scope.orgLockSQL == lockOrgForPolicySQL {
		ownersOrgSQL = holdOwnersOrgForPolicySQL
	}
	if err := holdActorIn(ctx, tx, scope.orgID, scope.actorID, ownersOrgSQL); err != nil {
		return locked, err
	}
	if err := tx.QueryRowContext(ctx, scope.orgLockSQL, scope.orgID).Scan(&locked.accountableID); err != nil {
		return locked, notFoundAs(err, storage.ErrOrgNotFound)
	}
	people := distinctPeople(append([]string{scope.actorID, scope.targetID}, scope.alsoPeople...)...)
	if err := lockUsers(ctx, tx, scope); err != nil {
		return locked, err
	}
	if err := lockAccount(ctx, tx, scope); err != nil {
		return locked, err
	}
	if err := lockPeople(ctx, tx, scope.orgID, people); err != nil {
		return locked, err
	}
	var err error
	if locked.roles, err = lockOwnersAndMember(ctx, tx, storage.MemberChange{OrgID: scope.orgID, UserID: scope.actorID}, people...); err != nil {
		return locked, err
	}
	locked.actor, err = loadActor(ctx, tx, scope.orgID, scope.actorID, locked.roles[scope.actorID])
	return locked, err
}

func distinctPeople(ids ...string) []string {
	var people []string
	for _, id := range ids {
		if id != "" && !slices.Contains(people, id) {
			people = append(people, id)
		}
	}
	return people
}

func lockUsers(ctx context.Context, tx *sql.Tx, scope changeScope) error {
	var present int
	if scope.targetID != "" {
		if err := tx.QueryRowContext(ctx, lockUserSQL, scope.targetID).Scan(&present); err != nil {
			return notFoundAs(err, storage.ErrUserNotFound)
		}
	}
	if scope.actorID == scope.targetID {
		return nil
	}
	err := tx.QueryRowContext(ctx, lockUserSQL, scope.actorID).Scan(&present)
	return notFoundAs(err, storage.ErrActorNotAllowed)
}

// lockAccount share-locks the service account a write changes, so a delete of it waits for the write and a
// write that comes after a delete finds no account. Every IAM write already queues on the owner rows, so
// writes need no further lock among themselves; only the delete of the account is outside that queue.
func lockAccount(ctx context.Context, tx *sql.Tx, scope changeScope) error {
	if scope.accountID == "" {
		return nil
	}
	var present int
	err := tx.QueryRowContext(ctx, lockAccountSQL, scope.accountID, scope.orgID).Scan(&present)
	return notFoundAs(err, storage.ErrServiceAccountNotFound)
}

// lockPeople takes each person's advisory lock, lowest key first. Two people who share a key wait on one
// lock, which is only a wait.
func lockPeople(ctx context.Context, tx *sql.Tx, orgID string, people []string) error {
	type keyed struct {
		key  int32
		name string
	}
	order := make([]keyed, 0, len(people))
	for _, id := range people {
		name := orgID + "/" + id
		var key int32
		if err := tx.QueryRowContext(ctx, personLockKeySQL, name).Scan(&key); err != nil {
			return err
		}
		order = append(order, keyed{key, name})
	}
	sort.Slice(order, func(i, j int) bool { return order[i].key < order[j].key })
	for _, one := range order {
		if _, err := tx.ExecContext(ctx, lockPersonSQL, iamPersonLockSpace, one.name); err != nil {
			return err
		}
	}
	return nil
}

func notFoundAs(err, replacement error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return replacement
	}
	return err
}

package postgres

import (
	"context"
	"database/sql"
	"sort"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// An undo of a change of address gives the account back every organization it handed over since the cut-off
// (EXC-1301): whoever held the account could have handed it to a helper, whom the undo then could not remove.
const (
	// The organization rows are held FOR UPDATE, as a transfer holds them, in id order and before any member lock.
	handedOverOrgsSQL = `SELECT o.id, o.name FROM orgs o WHERE o.owner_id <> $1 AND EXISTS (SELECT 1 FROM org_ownership_transfers t WHERE t.org_id = o.id AND t.from_user_id = $1 AND t.transferred_at >= $2) ORDER BY o.id FOR UPDATE OF o`
	orgOwnerEmailSQL  = `SELECT u.email FROM orgs o JOIN users u ON u.id = o.owner_id WHERE o.id = $1`
	returnOrgSQL      = `UPDATE orgs SET owner_id = $2, updated_at = $3 WHERE id = $1`
)

// What another account's pending deletion holds of a returned organization stops being its own. What it had
// already scheduled joins the account's restore, which the sweep carries out as it does after a cancel; what it
// had only listed is dropped. $1 is the account and $2 the returned organizations.
const (
	lockOtherDeletionsSQL = `SELECT 1 FROM account_deletions d WHERE d.user_id <> $1 AND d.status = 'pending' AND EXISTS (SELECT 1 FROM database_instances i WHERE i.org_id = ANY($2) AND (i.project_id = ANY(d.scheduled_projects) OR i.project_id = ANY(d.queued_projects))) ORDER BY d.user_id FOR UPDATE OF d`
	restoreReturnedSQL    = `INSERT INTO account_deletions (user_id, status, requested_by, requested_at, due_at, queued_projects, restored_at, restore_due, busy_until) SELECT $1, 'restoring', 'self', min(d.requested_at), now(), array_agg(i.project_id), now(), COALESCE(jsonb_object_agg(i.project_id, COALESCE(d.restore_due -> i.project_id, to_jsonb(i.deletion_due_at))) FILTER (WHERE d.restore_due ? i.project_id OR (i.status = 'PENDING_DELETION' AND i.deletion_due_at IS NOT NULL)), '{}'::jsonb), now() FROM account_deletions d JOIN database_instances i ON i.project_id = ANY(d.queued_projects) WHERE d.user_id <> $1 AND d.status = 'pending' AND i.org_id = ANY($2) HAVING count(*) > 0 ON CONFLICT (user_id) DO UPDATE SET status = CASE WHEN account_deletions.status = 'confirming' THEN 'restoring' ELSE account_deletions.status END, confirm_hash = CASE WHEN account_deletions.status = 'confirming' THEN NULL ELSE account_deletions.confirm_hash END, requested_at = LEAST(account_deletions.requested_at, EXCLUDED.requested_at), restored_at = EXCLUDED.restored_at, queued_projects = account_deletions.queued_projects || EXCLUDED.queued_projects, restore_due = account_deletions.restore_due || EXCLUDED.restore_due, busy_until = CASE WHEN account_deletions.status = 'pending' THEN account_deletions.busy_until ELSE now() END`
	dropFromOthersSQL     = `UPDATE account_deletions d SET scheduled_projects = ARRAY(SELECT p FROM unnest(d.scheduled_projects) p WHERE p NOT IN (SELECT project_id FROM database_instances WHERE org_id = ANY($2))), queued_projects = ARRAY(SELECT p FROM unnest(d.queued_projects) p WHERE p NOT IN (SELECT project_id FROM database_instances WHERE org_id = ANY($2))), restore_due = d.restore_due - ARRAY(SELECT project_id FROM database_instances WHERE org_id = ANY($2)) WHERE d.user_id <> $1 AND d.status = 'pending'`
	// Copies another account's request shortened to its day 20 get their own date again, as after its cancel.
	keepReturnedBackupsSQL        = `UPDATE retained_backups b SET purge_after = b.deleted_at + make_interval(secs => $3) FROM account_deletions d WHERE d.user_id <> $1 AND b.org_id = ANY($2) AND b.purge_after = d.requested_at + interval '20 days' AND b.purge_after > now()`
	keepReturnedServiceBackupsSQL = `UPDATE retained_service_backups b SET retained_until = b.deleted_at + make_interval(secs => $3) FROM account_deletions d WHERE d.user_id <> $1 AND b.org_id = ANY($2) AND b.retained_until = d.requested_at + interval '20 days' AND b.retained_until > now()`
)

// takeFromOtherDeletions reports whether any database of the returned organizations is being brought back.
func takeFromOtherDeletions(ctx context.Context, tx *sql.Tx, userID string, orgs []handedOverOrg) (bool, error) {
	ids := make([]string, 0, len(orgs))
	for _, org := range orgs {
		ids = append(ids, org.id)
	}
	if _, err := tx.ExecContext(ctx, lockOtherDeletionsSQL, userID, pq.Array(ids)); err != nil {
		return false, err
	}
	restoring, err := execCount(ctx, tx, restoreReturnedSQL, userID, pq.Array(ids))
	if err != nil {
		return false, err
	}
	for _, query := range []string{keepReturnedBackupsSQL, keepReturnedServiceBackupsSQL} {
		if _, err := tx.ExecContext(ctx, query, userID, pq.Array(ids), storage.RetainedServiceBackupPeriod.Seconds()); err != nil {
			return false, err
		}
	}
	_, err = tx.ExecContext(ctx, dropFromOthersSQL, userID, pq.Array(ids))
	return restoring > 0, err
}

// handedOverOrg is an organization the undo gives back.
type handedOverOrg struct{ id, name string }

func lockHandedOverOrgs(ctx context.Context, tx *sql.Tx, scope revokeScope) ([]handedOverOrg, error) {
	rows, err := tx.QueryContext(ctx, handedOverOrgsSQL, scope.userID, scope.since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var orgs []handedOverOrg
	for rows.Next() {
		var org handedOverOrg
		if err := rows.Scan(&org.id, &org.name); err != nil {
			return nil, err
		}
		orgs = append(orgs, org)
	}
	return orgs, rows.Err()
}

// withReturnedOwner adds the account itself to the people locked in each organization it gets back, in org order.
func withReturnedOwner(added []addedMember, orgs []handedOverOrg, userID string) []addedMember {
	people := append([]addedMember{}, added...)
	for _, org := range orgs {
		people = append(people, addedMember{orgID: org.id, userID: userID})
	}
	sort.SliceStable(people, func(i, j int) bool { return people[i].orgID < people[j].orgID })
	return people
}

// returnOwnership makes the account the accountable owner again, and an Owner whatever was done to its
// membership meanwhile. It runs before the added members go, so an organization is never left without an Owner.
func returnOwnership(ctx context.Context, tx *sql.Tx, scope revokeScope, undone *domain.StudioEmailRevert) error {
	if len(scope.returned) == 0 {
		return nil
	}
	restoring, err := takeFromOtherDeletions(ctx, tx, scope.userID, scope.returned)
	if err != nil {
		return err
	}
	undone.DatabasesRestoring = restoring
	for _, org := range scope.returned {
		who := storage.MemberChange{OrgID: org.id, ActorID: scope.userID, UserID: scope.userID}
		have, err := loadHeld(ctx, tx, who, scope.held[org.id].roles[scope.userID])
		if err != nil {
			return err
		}
		want := access{role: domain.OrgRoleOwner, grants: map[grantKey]bool{}}
		for key, denies := range have.access.grants {
			if !denies {
				want.grants[key] = false
			}
		}
		if err := writeAccess(ctx, tx, who, have, want); err != nil {
			return err
		}
		if err := moveOwnerBack(ctx, tx, scope, org, undone); err != nil {
			return err
		}
		scope.held[org.id].roles[scope.userID] = domain.OrgRoleOwner
		undone.OwnershipReturned = append(undone.OwnershipReturned, org.name)
	}
	return nil
}

// moveOwnerBack makes the account accountable for the organization again, noting whom it is taken from.
func moveOwnerBack(ctx context.Context, tx *sql.Tx, scope revokeScope, org handedOverOrg, undone *domain.StudioEmailRevert) error {
	taken := domain.TakenOwnership{OrgName: org.name}
	if err := tx.QueryRowContext(ctx, orgOwnerEmailSQL, org.id).Scan(&taken.Email); err != nil {
		return err
	}
	undone.OwnershipTaken = append(undone.OwnershipTaken, taken)
	if _, err := tx.ExecContext(ctx, returnOrgSQL, org.id, scope.userID, scope.now); err != nil {
		return err
	}
	return noteAccountWorkTx(ctx, tx, storage.DueAccountOpen, scope.userID, adminconsole.FinishQuiet)
}

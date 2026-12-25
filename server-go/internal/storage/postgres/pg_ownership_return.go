package postgres

import (
	"context"
	"database/sql"
	"sort"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// An undo of a change of address gives the account back every organization it handed over since the cut-off
// (EXC-1301): whoever held the account could have handed it to a helper, whom the undo then could not remove.
const (
	// The organization rows are held FOR UPDATE, as a transfer holds them, in id order and before any member lock.
	handedOverOrgsSQL = `SELECT o.id, o.name FROM orgs o WHERE o.owner_id <> $1 AND EXISTS (SELECT 1 FROM org_ownership_transfers t WHERE t.org_id = o.id AND t.from_user_id = $1 AND t.transferred_at >= $2) ORDER BY o.id FOR UPDATE OF o`
	returnOrgSQL      = `UPDATE orgs SET owner_id = $2, updated_at = $3 WHERE id = $1`
)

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
		if _, err := tx.ExecContext(ctx, returnOrgSQL, org.id, scope.userID, scope.now); err != nil {
			return err
		}
		scope.held[org.id].roles[scope.userID] = domain.OrgRoleOwner
		undone.OwnershipReturned = append(undone.OwnershipReturned, org.name)
	}
	return nil
}

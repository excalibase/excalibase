package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// memberWrite is who adds or removes whom, and the right it needs in the organization.
type memberWrite struct {
	orgID, actorID, userID string
	needs                  authz.Action
}

func projectMemberWrite(orgID, actorID, userID string) memberWrite {
	return memberWrite{orgID: orgID, actorID: actorID, userID: userID, needs: authz.IAMManageProjectMembers}
}

// holdMemberWrite holds the organization and the two people, in the order of every membership write, and asks the
// actor's right, as the other changes of an organization do. The caller holds the actor (holdActorIn).
func holdMemberWrite(ctx context.Context, tx *sql.Tx, write memberWrite) error {
	if err := holdOrg(ctx, tx, write.orgID); err != nil {
		return err
	}
	if err := lockPeople(ctx, tx, write.orgID, distinctPeople(write.actorID, write.userID)); err != nil {
		return err
	}
	return refuseUnlessMay(ctx, tx, write)
}

// holdOrg keeps the organization, and whom it answers to, as it is until the write commits.
func holdOrg(ctx context.Context, tx *sql.Tx, orgID string) error {
	var accountableID string
	if err := tx.QueryRowContext(ctx, lockOrgSQL, orgID).Scan(&accountableID); err != nil {
		return fmt.Errorf("hold the organization: %w", notFoundAs(err, storage.ErrOrgNotFound))
	}
	return nil
}

// refuseUnlessMay asks whether the actor holds the right now.
func refuseUnlessMay(ctx context.Context, tx *sql.Tx, write memberWrite) error {
	return refuseUnlessService(ctx, tx, write.orgID, write.actorID, func(holder actorState) error {
		if !holder.may(write.needs) {
			return storage.ErrActorNotAllowed
		}
		return nil
	})
}

// refuseMemberChangeFrom asks whether the actor may still change this member: give the role, or remove them when
// newRole is "". Leaving needs no right.
func refuseMemberChangeFrom(ctx context.Context, tx *sql.Tx, member storage.MemberChange, newRole string) error {
	if newRole != "" {
		return refuseRoleFrom(ctx, tx, member.OrgID, member.ActorID, newRole)
	}
	if member.ActorID == member.UserID {
		return nil
	}
	return refuseUnlessMay(ctx, tx, memberWrite{orgID: member.OrgID, actorID: member.ActorID, needs: authz.IAMRemoveMember})
}

const removeProjectMemberSQL = `DELETE FROM project_members m WHERE ` + memberOfProject + ` AND m.user_id = $2`

// RemoveProjectMember takes the person off the project while the actor may still do so. Somebody who is not on it is
// no failure, so two removals at once are both answered.
func (s *Store) RemoveProjectMember(ctx context.Context, projectID string, member storage.MemberChange) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := holdActorIn(ctx, tx, member.OrgID, member.ActorID, holdOwnersOrgSQL); err != nil {
			return err
		}
		if err := holdMemberWrite(ctx, tx, projectMemberWrite(member.OrgID, member.ActorID, member.UserID)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, removeProjectMemberSQL, projectID, member.UserID) // NOSONAR: a constant statement, the values are bound
		return err
	})
}

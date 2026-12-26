package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	endSenderInvitesSQL = `DELETE FROM pending_invites WHERE org_id = $1 AND invited_by = $2 AND role = $3`
	isServiceUserSQL    = `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1 AND kind = $2)`
)

// refuseInviteAs is the rule for the person sending an invite, as the transaction has them now: they hold the
// right to invite, and the role they give allows nothing they may not do themselves.
func (a actorState) refuseInviteAs(role string) error {
	if !a.may(authz.IAMInviteMember) {
		return storage.ErrActorNotAllowed
	}
	return a.refuseRole(role)
}

// refuseRole is the rule that nobody gives a role that allows more than they may do themselves.
func (a actorState) refuseRole(role string) error {
	given, found := iam.ManagedForRole(role)
	if !found {
		return fmt.Errorf("%w: unknown role", storage.ErrBeyondActor)
	}
	return a.refuseBeyond(given, iam.ScopeAll, "")
}

// refuseRoleChange is the rule for the person changing a member's role, as the transaction has them now: they
// hold the right to change roles, and the role they give allows nothing they may not do themselves.
func (a actorState) refuseRoleChange(role string) error {
	if !a.may(authz.IAMUpdateMember) {
		return storage.ErrActorNotAllowed
	}
	return a.refuseRole(role)
}

// isInviteRefusal tells an invite the sender may not send from a failure to find out.
func isInviteRefusal(err error) bool {
	return errors.Is(err, storage.ErrActorNotAllowed) || errors.Is(err, storage.ErrBeyondActor)
}

// endInvitesBeyondSender drops the person's pending invites that they may no longer send.
func endInvitesBeyondSender(ctx context.Context, tx *sql.Tx, orgID, sender string) error {
	holder, err := loadActor(ctx, tx, orgID, sender, "")
	if err != nil {
		return err
	}
	for _, role := range orgRoles {
		if refusal := holder.refuseInviteAs(role); refusal == nil {
			continue
		} else if !isInviteRefusal(refusal) {
			return refusal
		}
		if _, err := tx.ExecContext(ctx, endSenderInvitesSQL, orgID, sender, role); err != nil {
			return err
		}
	}
	return nil
}

// refuseInviteFrom asks the same when an invite is filed and when it is redeemed.
func refuseInviteFrom(ctx context.Context, tx *sql.Tx, orgID, sender, role string) error {
	return refuseUnlessService(ctx, tx, orgID, sender, func(holder actorState) error { return holder.refuseInviteAs(role) })
}

// refuseRoleFrom asks whether the actor may still change roles, and give this one.
func refuseRoleFrom(ctx context.Context, tx *sql.Tx, orgID, actor, role string) error {
	return refuseUnlessService(ctx, tx, orgID, actor, func(holder actorState) error { return holder.refuseRoleChange(role) })
}

// refuseUnlessService judges a person by what they hold in the org. A service principal of the platform acts
// without a membership.
func refuseUnlessService(ctx context.Context, tx *sql.Tx, orgID, person string, refuse func(actorState) error) error {
	var service bool
	if err := tx.QueryRowContext(ctx, isServiceUserSQL, person, domain.UserKindService).Scan(&service); err != nil || service {
		return err
	}
	holder, err := loadActor(ctx, tx, orgID, person, "")
	if err != nil {
		return err
	}
	return refuse(holder)
}

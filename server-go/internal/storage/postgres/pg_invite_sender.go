package postgres

import (
	"context"
	"database/sql"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	endSenderInvitesSQL = `DELETE FROM pending_invites WHERE org_id = $1 AND invited_by = $2`
	isServiceUserSQL    = `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1 AND kind = $2)`
)

// mayStillInvite is whether the person holds the right to invite into the org as the transaction has them now.
func mayStillInvite(ctx context.Context, tx *sql.Tx, orgID, sender string) (bool, error) {
	holder, err := loadActor(ctx, tx, orgID, sender, "")
	if err != nil {
		return false, err
	}
	return holder.may(authz.IAMInviteMember), nil
}

// endInvitesBeyondSender drops the person's pending invites once they may no longer invite.
func endInvitesBeyondSender(ctx context.Context, tx *sql.Tx, orgID, sender string) error {
	may, err := mayStillInvite(ctx, tx, orgID, sender)
	if err != nil || may {
		return err
	}
	_, err = tx.ExecContext(ctx, endSenderInvitesSQL, orgID, sender)
	return err
}

// mayRedeemFrom is the same question when an invite is redeemed. A service principal of the platform
// invites without a membership.
func mayRedeemFrom(ctx context.Context, tx *sql.Tx, orgID, sender string) (bool, error) {
	var service bool
	if err := tx.QueryRowContext(ctx, isServiceUserSQL, sender, domain.UserKindService).Scan(&service); err != nil || service {
		return service, err
	}
	return mayStillInvite(ctx, tx, orgID, sender)
}

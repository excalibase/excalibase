package postgres

import (
	"context"
	"database/sql"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// GrantOrgOwnerInTx makes a member of the org an Owner inside the caller's transaction, through the same
// locks, owner rules and attachment write as a role change. Only someone with a member row qualifies: a
// person who holds attachments alone (a deny, or no org-wide role) could not hold an Owner row. An Owner
// already is left as they are. The ownership transfer (EXC-989) runs it with the org row locked FOR UPDATE.
func GrantOrgOwnerInTx(ctx context.Context, tx *sql.Tx, change storage.MemberChange) error {
	// The pass opens the ports of the organisation for its new owner (EXC-1589).
	if err := noteAccountWorkTx(ctx, tx, storage.DueAccountOpen, change.UserID, adminconsole.FinishQuiet); err != nil {
		return err
	}
	return changePrincipalInTx(ctx, tx, principalChange{who: change, needs: authz.IAMUpdateMember,
		derive: func(have held, _ bool) (access, error) {
			if have.rowRole == "" {
				return have.access, storage.ErrOrgMemberNotFound
			}
			want := have.access.clone()
			want.role = domain.OrgRoleOwner
			return want, nil
		}})
}

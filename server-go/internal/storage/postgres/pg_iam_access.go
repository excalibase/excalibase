package postgres

import (
	"context"
	"database/sql"
	"maps"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const sourceMirror = "mirror"

const loadAttachmentsSQL = `SELECT a.source, COALESCE(a.managed_policy, ''), COALESCE(a.custom_policy_id, ''), a.scope, COALESCE(p.has_deny, false)
	FROM iam_attachments a
	LEFT JOIN iam_policies p ON p.id = a.custom_policy_id AND p.org_id = a.org_id
	WHERE a.org_id = $1 AND a.user_id = $2`

// orgRoles is every role the member table accepts.
var orgRoles = []string{domain.OrgRoleViewer, domain.OrgRoleDeveloper, domain.OrgRoleAdmin, domain.OrgRoleOwner}

// grantKey is one attachment as the unique index sees it.
type grantKey struct{ managed, custom, scope string }

// access is what a person holds, whatever rows it sits in: the one org-wide managed role and every
// other attachment, each with whether its policy bears a deny.
type access struct {
	role   string
	grants map[grantKey]bool
}

func (a access) clone() access { return access{role: a.role, grants: maps.Clone(a.grants)} }

func (a access) bearsDeny() bool {
	for _, denies := range a.grants {
		if denies {
			return true
		}
	}
	return false
}

// keepsRow is row 1 of the rollback table: a role and no deny.
func (a access) keepsRow() bool { return a.role != "" && !a.bearsDeny() }

func (a access) holdsAnything() bool { return a.role != "" || len(a.grants) > 0 }

func (a access) count() int {
	if a.role != "" {
		return len(a.grants) + 1
	}
	return len(a.grants)
}

// storedRows is the attachments an access takes up when the person has no member row: the role is
// then an attachment too.
func (a access) storedRows(keepsRow bool) map[grantKey]bool {
	rows := maps.Clone(a.grants)
	if a.role != "" && !keepsRow {
		rows[grantKey{managed: managedIDOf(a.role), scope: iam.ScopeAll}] = false
	}
	return rows
}

// held is the person as the database has them, read under the locks.
type held struct {
	rowRole string
	access  access
	stored  map[grantKey]bool
}

func managedIDOf(role string) string {
	policy, _ := iam.ManagedForRole(role)
	return policy.ID()
}

func roleOfManaged(managedID string) string {
	for _, role := range orgRoles {
		if managedIDOf(role) == managedID {
			return role
		}
	}
	return ""
}

func validRole(role string) bool {
	for _, known := range orgRoles {
		if role == known {
			return true
		}
	}
	return false
}

// loadHeld reads one person's attachments. Mirror rows only restate the member row, so they are skipped.
func loadHeld(ctx context.Context, tx *sql.Tx, who storage.MemberChange, rowRole string) (held, error) {
	state := held{rowRole: rowRole, access: access{role: rowRole, grants: map[grantKey]bool{}}, stored: map[grantKey]bool{}}
	rows, err := tx.QueryContext(ctx, loadAttachmentsSQL, who.OrgID, who.UserID)
	if err != nil {
		return state, err
	}
	defer rows.Close()
	for rows.Next() {
		var source string
		var key grantKey
		var denies bool
		if err := rows.Scan(&source, &key.managed, &key.custom, &key.scope, &denies); err != nil {
			return state, err
		}
		if source == sourceMirror {
			continue
		}
		state.stored[key] = denies
		if key.managed != "" && key.scope == iam.ScopeAll {
			if rowRole == "" {
				state.access.role = roleOfManaged(key.managed)
			}
			continue
		}
		state.access.grants[key] = denies
	}
	return state, rows.Err()
}

// refuseChange applies the owner rules to a change from have to want, in the order of today's
// member checks: last owner, then who may act. The accountable owner stays an owner.
func refuseChange(roles map[string]string, who storage.MemberChange, accountableID string, have held, want access) error {
	wasOwnerRow := have.rowRole == domain.OrgRoleOwner
	staysOwnerRow := want.keepsRow() && want.role == domain.OrgRoleOwner
	if wasOwnerRow && !staysOwnerRow && ownersIn(roles) <= 1 {
		return storage.ErrLastOwner
	}
	if who.UserID == accountableID && !staysOwnerRow {
		return storage.ErrAccountableOwner
	}
	touchesOwner := have.access.role == domain.OrgRoleOwner || want.role == domain.OrgRoleOwner
	if touchesOwner && roles[who.ActorID] != domain.OrgRoleOwner {
		return storage.ErrOwnerOnly
	}
	return nil
}

func ownersIn(roles map[string]string) int {
	owners := 0
	for _, role := range roles {
		if role == domain.OrgRoleOwner {
			owners++
		}
	}
	return owners
}

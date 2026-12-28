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

const loadAttachmentsSQL = `SELECT a.source, COALESCE(a.managed_policy, ''), COALESCE(a.custom_policy_id, ''), a.scope, COALESCE(p.has_deny, false),
		COALESCE(p.version, 0), COALESCE(p.document::text, '')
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
	rowRole  string
	access   access
	stored   map[grantKey]bool
	policies map[string]*iam.Policy
}

func managedIDOf(role string) string {
	policy, known := iam.ManagedForRole(role)
	if !known {
		return ""
	}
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
// It runs after the person's locks are held, as a new statement, so it sees what a writer that held them
// before us committed.
func loadHeld(ctx context.Context, tx *sql.Tx, who storage.MemberChange, rowRole string) (held, error) {
	state := held{rowRole: rowRole, access: access{role: rowRole, grants: map[grantKey]bool{}}, stored: map[grantKey]bool{},
		policies: map[string]*iam.Policy{}}
	rows, err := loadAttachmentRows(ctx, tx, who.OrgID, who.UserID)
	if err != nil {
		return state, err
	}
	for _, row := range rows {
		if row.source == sourceMirror {
			continue
		}
		state.stored[row.key] = row.denies
		if row.key.custom != "" {
			state.policies[row.key.custom] = row.policy
		}
		if row.key.managed != "" && row.key.scope == iam.ScopeAll {
			if rowRole == "" {
				state.access.role = roleOfManaged(row.key.managed)
			}
			continue
		}
		state.access.grants[row.key] = row.denies
	}
	return state, nil
}

// refuseChange applies the owner rules to a change from have to want, in the order of today's
// member checks: last owner, the accountable owner, then who may act. The accountable owner is never
// taken out of the org, nor moved from an Owner row, and takes no deny beside the Owner role. A change
// that touches owner-level power, held before or after, is for an Owner.
func refuseChange(roles map[string]string, who storage.MemberChange, accountableID string, have held, want access) error {
	wasOwnerRow := have.rowRole == domain.OrgRoleOwner
	losesOwnerRow := wasOwnerRow && !(want.keepsRow() && want.role == domain.OrgRoleOwner)
	if losesOwnerRow && ownersIn(roles) <= 1 {
		return storage.ErrLastOwner
	}
	leaves := !want.holdsAnything() || have.rowRole != "" && !want.keepsRow()
	deniedOwner := want.role == domain.OrgRoleOwner && want.bearsDeny()
	if who.UserID == accountableID && (leaves || losesOwnerRow || deniedOwner) {
		return storage.ErrAccountableOwner
	}
	touchesOwner := reachesOwner(have.access, have.policies) || reachesOwner(want, have.policies)
	// A person who gives up everything they hold takes nothing from anyone.
	givesUpOwn := who.ActorID == who.UserID && !want.holdsAnything()
	if touchesOwner && !givesUpOwn && roles[who.ActorID] != domain.OrgRoleOwner {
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

package routepolicy

import (
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
)

// checkedInHandlers are the actions no route declares: a handler checks one on
// top of its route's own action. Each names the org role that holds it today.
var checkedInHandlers = map[authz.Action]string{
	authz.DatabaseCreateServiceKey:   roleAdmin,
	authz.DatabaseCreateLoginRole:    roleAdmin,
	authz.ProjectRevokeMemberAiToken: roleAdmin,
	authz.AppReadEnvValues:           roleDeveloper,
	authz.AuthSetSignUpPolicy:        roleAdmin,
	authz.DatabaseOpenSSHTunnel:      roleDeveloper,
	// A Viewer lists the names only; the handler reads a value out for this one.
	authz.ProjectReadSharedVariableValues: roleDeveloper,
}

var actionRoles = buildActionRoles()

func buildActionRoles() map[authz.Action]string {
	roles := make(map[authz.Action]string, 256)
	for action, role := range checkedInHandlers {
		roles[action] = role
	}
	for _, row := range Table() {
		if role := orgRoleOf(row); row.Action != "" && role != "" {
			roles[row.Action] = role
		}
	}
	return roles
}

// orgRoleOf is the lowest org role the row lets in, or "" when the row asks
// for no org role: a staff route, or one that names no tenant.
func orgRoleOf(row Row) string {
	switch {
	case row.Permission != "":
		return ""
	case row.MinRole != "":
		return row.MinRole
	case row.BodyOrgRole != "":
		return row.BodyOrgRole
	case row.Param != "":
		return roleViewer
	default:
		return ""
	}
}

// RoleFor is the lowest org role that holds the action today, and false for an
// action no org role holds: an unknown one, a staff one, or one with no tenant.
func RoleFor(action authz.Action) (string, bool) {
	role, known := actionRoles[action]
	return role, known
}

// RoleHolds reports whether the org role holds the action today. It is the one
// place a role answers for an action, until policies do.
func RoleHolds(role string, action authz.Action) bool {
	lowest, known := RoleFor(action)
	return known && auth.OrgRoleAtLeast(role, lowest)
}

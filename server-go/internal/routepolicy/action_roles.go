package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

// checkedInHandlers are the actions no route declares: a handler checks one on
// top of its route's own action. Each names the org role that holds it today.
var checkedInHandlers = map[authz.Action]string{}

// RoleFor is the lowest org role that holds the action today, and false for an
// action no org role holds: an unknown one, a staff one, or one with no tenant.
func RoleFor(action authz.Action) (string, bool) {
	return "", false
}

// RoleHolds reports whether the org role holds the action today. It is the one
// place a role answers for an action, until policies do.
func RoleHolds(role string, action authz.Action) bool {
	return false
}

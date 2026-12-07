package handler

import (
	"actionargs/authz"
	"actionargs/domain"
)

type check struct{ Action authz.Action }

func allowed() bool {
	return authz.May(authz.DatabaseCreate) && check{Action: authz.DatabaseCreate}.Action != ""
}

func roleAsArgument() bool { return authz.May(domain.OrgRoleAdmin) }

func literalAsArgument() bool { return authz.May("database:Create") }

func roleAsField() check { return check{Action: domain.OrgRoleAdmin} }

func roleInASlice() []authz.Action { return []authz.Action{domain.OrgRoleAdmin} }

var roleInAVar authz.Action = domain.OrgRoleAdmin

func roleReturned() authz.Action { return (domain.OrgRoleAdmin) }

func roleInParens() bool { return authz.May((domain.OrgRoleAdmin)) }

func roleCompared(action authz.Action) bool { return action == domain.OrgRoleAdmin }

func noAction(action authz.Action) bool { return action == "" }

func converted() bool { return authz.May(authz.Action("database:Create")) }

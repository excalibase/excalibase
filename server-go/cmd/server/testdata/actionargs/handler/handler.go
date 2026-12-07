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

package bypass

import (
	"strings"

	"rolescan/domain"
)

type Access struct{ Member *domain.OrgMember }

func (a *Access) RoleAtLeast(string) bool { return true }

func roleHolds(string, string) bool { return true }

func LiteralOnTheRight(m *domain.OrgMember) bool { return m.Role == "admin" }

func ConstantOnTheLeft(m *domain.OrgMember) bool { return domain.OrgRoleAdmin == m.Role }

func SwitchOnTheRole(m *domain.OrgMember) int {
	switch m.Role {
	case "owner":
		return 1
	}
	return 0
}

func MethodValueNeverCalled(a *Access) func(string) bool { return a.RoleAtLeast }

func HelperCalledDirectly() bool { return roleHolds("admin", "org:Delete") }

func RoleCopiedToALocal(m *domain.OrgMember) string {
	role := m.Role
	return role
}

func RoleOfAnOrg(o *domain.Org) string { return o.Role }

func RoleTypedAsOrgRole(t *domain.Typed) domain.OrgRole { return t.Role }

func LiteralComparedToARoleName(roleName string) bool { return roleName != "viewer" }

func NotARoleVariable(user string) bool { return user == "admin" }

func ProjectRoleIsAnotherLadder(p *domain.ProjectMember) string { return p.Role }

func NothingToDoWithRoles(n int) int { return n + 1 }

type AliasOfMember = domain.OrgMember

type DefinedFromMember domain.OrgMember

type EmbedsMember struct{ *domain.OrgMember }

func ThroughAnAlias(m *AliasOfMember) string { return m.Role }

func ThroughADefinedType(m *DefinedFromMember) string { return m.Role }

func ThroughEmbedding(e EmbedsMember) string { return e.Role }

const adminName = "admin"

func NamedConstant(role string) bool { return role == adminName }

func Parenthesised(role string) bool { return role == ("admin") }

func EqualFoldArgument(role string) bool { return strings.EqualFold(role, "owner") }

func MapLiteralKeys() map[string]bool { return map[string]bool{"viewer": true, "owner": true} }

type Pair[A, B any] struct{}

func (Pair[A, B]) RoleAtLeast() {}

var PackageLevelVar = domain.OrgRoleOwner

func OneKeyIsNotARoleTable() map[string]bool { return map[string]bool{"admin": true} }

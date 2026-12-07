package bypass

import "rolescan/domain"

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

func LiteralComparedToAnyName(name string) bool { return name != "viewer" }

func ProjectRoleIsAnotherLadder(p *domain.ProjectMember) string { return p.Role }

func NothingToDoWithRoles(n int) int { return n + 1 }

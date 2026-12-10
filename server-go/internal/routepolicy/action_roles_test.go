package routepolicy

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
)

var orgRoles = []string{roleViewer, roleDeveloper, roleAdmin, roleOwner}

// roleOfRung is the org role a rung stands for, or "" when no org role does.
func roleOfRung(rung string) string {
	switch rung {
	case "member":
		return roleViewer
	case roleViewer, roleDeveloper, roleAdmin, roleOwner:
		return rung
	default:
		return ""
	}
}

func TestRoleHoldsEachRouteActionFromItsRungUp(t *testing.T) {
	for _, row := range Table() {
		if row.Action == "" {
			continue
		}
		lowest := roleOfRung(rung(row))
		for _, role := range orgRoles {
			want := lowest != "" && auth.OrgRoleAtLeast(role, lowest)
			if got := RoleHolds(role, row.Action); got != want {
				t.Errorf("%s holds %s: got %v, want %v (rung %s)", role, row.Action, got, want, rung(row))
			}
		}
	}
}

func TestRoleHoldsEachHandlerActionFromItsRoleUp(t *testing.T) {
	want := map[authz.Action]string{
		authz.DatabaseCreateServiceKey:        roleAdmin,
		authz.DatabaseCreateLoginRole:         roleAdmin,
		authz.ProjectRevokeMemberAiToken:      roleAdmin,
		authz.AppReadEnvValues:                roleDeveloper,
		authz.AuthSetSignUpPolicy:             roleAdmin,
		authz.DatabaseOpenSSHTunnel:           roleDeveloper,
		authz.ProjectReadSharedVariableValues: roleDeveloper,
	}
	if len(checkedInHandlers) != len(want) {
		t.Errorf("%d handler actions declared, want %d", len(checkedInHandlers), len(want))
	}
	for action, lowest := range want {
		for _, role := range orgRoles {
			if got := RoleHolds(role, action); got != auth.OrgRoleAtLeast(role, lowest) {
				t.Errorf("%s holds %s: got %v, want from %s up", role, action, got, lowest)
			}
		}
	}
}

func TestRoleHoldsNothingItCannotName(t *testing.T) {
	for _, role := range []string{"", "editor", "platform_admin"} {
		if RoleHolds(role, authz.AppList) {
			t.Errorf("unknown role %q holds a viewer action", role)
		}
	}
	for _, action := range []authz.Action{"", "app:Unknown", authz.PlatformManageVault, authz.SelfCreateOrg, authz.CatalogGet, authz.ProjectList} {
		if RoleHolds(roleOwner, action) {
			t.Errorf("an owner holds %q, which no org role answers for", action)
		}
		if role, ok := RoleFor(action); ok {
			t.Errorf("%q is answered by role %q", action, role)
		}
	}
}

func TestHandlerActionsAreNotRouteActions(t *testing.T) {
	for _, row := range Table() {
		if _, both := checkedInHandlers[row.Action]; both {
			t.Errorf("%s is declared by %v %s and as a handler check", row.Action, row.Methods, row.Pattern)
		}
	}
}

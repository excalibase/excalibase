package middleware

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestProjectAccessMay(t *testing.T) {
	member := func(role string) *ProjectAccess {
		return &ProjectAccess{Member: &domain.OrgMember{Role: role}}
	}
	cases := []struct {
		name   string
		access *ProjectAccess
		action authz.Action
		want   bool
	}{
		{"unresolved access", nil, authz.AppList, false},
		{"no membership", &ProjectAccess{}, authz.AppList, false},
		{"viewer reads", member(domain.OrgRoleViewer), authz.AppList, true},
		{"viewer does not deploy", member(domain.OrgRoleViewer), authz.AppDeploy, false},
		{"developer deploys", member(domain.OrgRoleDeveloper), authz.AppDeploy, true},
		{"developer reads no credentials", member(domain.OrgRoleDeveloper), authz.DatabaseGetCredentials, false},
		{"developer mints no service key", member(domain.OrgRoleDeveloper), authz.DatabaseCreateServiceKey, false},
		{"admin mints a service key", member(domain.OrgRoleAdmin), authz.DatabaseCreateServiceKey, true},
		{"admin does not delete the org", member(domain.OrgRoleAdmin), authz.OrgDelete, false},
		{"owner holds a staff action never", member(domain.OrgRoleOwner), authz.PlatformManageVault, false},
		{"platform admin holds what a role can", &ProjectAccess{PlatformAdmin: true}, authz.DatabaseGetCredentials, true},
		{"platform admin and an unknown action", &ProjectAccess{PlatformAdmin: true}, "app:Unknown", false},
		{"platform admin and a staff action", &ProjectAccess{PlatformAdmin: true}, authz.PlatformManageVault, false},
	}
	for _, c := range cases {
		if got := c.access.May(c.action); got != c.want {
			t.Errorf("%s: May(%s) = %v, want %v", c.name, c.action, got, c.want)
		}
	}
}

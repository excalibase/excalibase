package handler

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakepolicy"
)

// While the policies decide, what the rights endpoint says follows what they allow, whatever role a member row
// names, and the role it shows is the managed policy's.
func TestProjectRightsFollowThePolicies(t *testing.T) {
	standing := fakepolicy.Allow(authz.AppDelete)
	standing.RoleName = domain.OrgRoleDeveloper
	cases := []struct {
		name                     string
		access                   *custommw.ProjectAccess
		role                     string
		canDelete, canAdminister bool
	}{
		{"developer policy under an owner row", &custommw.ProjectAccess{Standing: standing, Member: &domain.OrgMember{Role: domain.OrgRoleOwner}}, domain.OrgRoleDeveloper, true, false},
		{"policy that allows both", &custommw.ProjectAccess{Standing: fakepolicy.Allow(authz.AppDelete, authz.ProjectDelete)}, "custom", true, true},
		{"policy that allows nothing", &custommw.ProjectAccess{Standing: fakepolicy.Allow(), Member: &domain.OrgMember{Role: domain.OrgRoleOwner}}, "custom", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := rightsFor(t, tc.access, "")
			if code != 200 || body["role"] != tc.role || body["canDelete"] != tc.canDelete || body["canAdminister"] != tc.canAdminister {
				t.Fatalf("got %d %v, want role %s canDelete %v canAdminister %v", code, body, tc.role, tc.canDelete, tc.canAdminister)
			}
		})
	}
}

package handler

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakepolicy"
)

// EXC-1376: the rights say whether copies may be changed by what the copies route asks, database:SetCopies,
// which a policy may allow without project:Delete, and the reverse.
func TestRightsAgreeWithTheCopiesRoute(t *testing.T) {
	for name, tc := range map[string]struct {
		access *custommw.ProjectAccess
		scopes string
		want   bool
	}{
		"SetCopies only":     {&custommw.ProjectAccess{Standing: fakepolicy.Allow(authz.DatabaseSetCopies)}, "", true},
		"ProjectDelete only": {&custommw.ProjectAccess{Standing: fakepolicy.Allow(authz.ProjectDelete)}, "", false},
		"admin role":         {memberAs("admin"), "", true},
		"developer role":     {memberAs("developer"), "", false},
		"read only token":    {memberAs("admin"), "read", false},
	} {
		if _, body := rightsFor(t, tc.access, tc.scopes); body["canSetCopies"] != tc.want {
			t.Errorf("%s: canSetCopies = %v, want %v", name, body["canSetCopies"], tc.want)
		}
	}
}

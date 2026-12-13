package membership

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakepolicy"
)

// A key that carries a policy works in that policy's org only, so the orgs it lists are that one; the owner's
// other orgs are not named, as GET /api/orgs/{other} already answers 404 (EXC-981).
func TestOrgsOfAKeyWithAPolicyIsThePolicysOrgOnly(t *testing.T) {
	home := &domain.Org{ID: "org-a", Role: domain.OrgRoleOwner}
	other := &domain.Org{ID: "org-b", Role: domain.OrgRoleOwner}
	store := bothLists{rows: []*domain.Org{home, other}, attached: []*domain.Org{other}}
	key := &domain.AccessToken{KeyID: "AK1", PolicyRef: "pol-a", PolicyOrgID: "org-a"}

	byRole := auth.SetToken(t.Context(), key)
	if orgs, err := OrgsOf(byRole, store, "u"); err != nil || len(orgs) != 1 || orgs[0].ID != "org-a" {
		t.Fatalf("while the roles decide: %v %v, want only org-a", orgIDs(orgs), err)
	}

	byPolicy := auth.SetToken(fakepolicy.Checker{"u": fakepolicy.Allow(authz.OrgGet)}.On(t.Context()), key)
	if orgs, err := OrgsOf(byPolicy, store, "u"); err != nil || len(orgs) != 1 || orgs[0].ID != "org-a" {
		t.Fatalf("while the policies decide: %v %v, want only org-a", orgIDs(orgs), err)
	}

	full := auth.SetToken(t.Context(), &domain.AccessToken{KeyID: "AK2"})
	if orgs, err := OrgsOf(full, store, "u"); err != nil || len(orgs) != 2 {
		t.Fatalf("a key with no policy lists every org of its owner: %v %v", orgIDs(orgs), err)
	}
}

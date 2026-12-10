package iam

import (
	"fmt"
	"sort"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// managedIDs name the built-in policies, one per org role, lowest first.
var managedIDs = []struct{ role, id string }{
	{domain.OrgRoleViewer, "ViewerAccess"},
	{domain.OrgRoleDeveloper, "DeveloperAccess"},
	{domain.OrgRoleAdmin, "AdminAccess"},
	{domain.OrgRoleOwner, "OwnerAccess"},
}

// managed is built once from the route table's rungs. A failure means the
// table and this package disagree, which the tests catch; it cannot depend on input.
var managed = sync.OnceValue(func() map[string]*Policy {
	policies := make(map[string]*Policy, len(managedIDs))
	for _, entry := range managedIDs {
		policy, err := Compile(entry.id, 1, managedDocument(entry.role))
		if err != nil {
			panic(fmt.Sprintf("managed policy %s: %v", entry.id, err))
		}
		policies[entry.role] = policy
	}
	return policies
})

// managedDocument allows every catalogued action the role holds today, read
// from routepolicy, so a new action lands on its rung with no list to edit here.
func managedDocument(role string) Document {
	var actions []string
	for _, action := range authz.All() {
		if routepolicy.RoleHolds(role, action) {
			actions = append(actions, string(action))
		}
	}
	sort.Strings(actions)
	return Document{Version: DocumentVersion, Statements: []Statement{{Effect: Allow, Actions: actions, Resources: []string{"*"}}}}
}

// ManagedPolicies are the four built-in policies, lowest rung first. Callers
// get their own slice; the policies themselves are immutable.
func ManagedPolicies() []*Policy {
	built := managed()
	out := make([]*Policy, len(managedIDs))
	for i, entry := range managedIDs {
		out[i] = built[entry.role]
	}
	return out
}

// ManagedForRole is the built-in policy that reproduces an org role.
func ManagedForRole(role string) (*Policy, bool) {
	policy, found := managed()[role]
	return policy, found
}

// IsManagedID reports whether id names a built-in policy.
func IsManagedID(id string) bool {
	for _, entry := range managedIDs {
		if entry.id == id {
			return true
		}
	}
	return false
}

// ManagedByID is the built-in policy with that id.
func ManagedByID(id string) (*Policy, bool) {
	policy, err := managedByID(id)
	return policy, err == nil
}

// ManagedRoleOf is the highest org role the org-wide managed policies among the grants reproduce, for display; ""
// when no grant is one. It decides nothing: a custom policy beside it can narrow or widen what the person does.
func ManagedRoleOf(grants []Grant) string {
	best := ""
	for rank, entry := range managedIDs {
		for _, grant := range grants {
			if grant.Scope == ScopeAll && grant.Policy != nil && grant.Policy.ID() == entry.id {
				best = managedIDs[rank].role
			}
		}
	}
	return best
}

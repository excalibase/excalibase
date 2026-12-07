package main

import "testing"

// No code asks which role a caller has except the functions in
// roleReadsAllowed; everything else asks for a named action, answered by
// mayInOrg, ProjectAccess.May or routepolicy.RoleHolds.
func TestRoleChecksAreOnlyWhereAllowed(t *testing.T) {
	uses, err := scanRoleUses("../..", "./...")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string][]string{}
	for _, use := range uses {
		found[use.key()] = append(found[use.key()], use.what)
	}
	for key, what := range found {
		if _, ok := roleReadsAllowed[key]; !ok {
			t.Errorf("%s reads an org role (%v): ask for a named action instead", key, what)
		}
	}
	for key := range roleReadsAllowed {
		if _, ok := found[key]; !ok {
			t.Errorf("%s no longer reads a role; drop its allowance", key)
		}
	}
}

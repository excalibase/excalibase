package main

import "testing"

// No code asks which role a caller has except the functions in
// roleReadsAllowed; everything else asks for a named action, answered by
// mayInOrg, ProjectAccess.May or routepolicy.RoleHolds.
//
// Known limits: a role copied through a struct conversion, reflection or JSON
// is not seen, and a check weakened inside an allowed function needs review.
func TestRoleChecksAreOnlyWhereAllowed(t *testing.T) {
	uses, err := scanRoleUses("../..", "./...")
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range roleReadProblems(uses, roleReadsAllowed) {
		t.Error(problem)
	}
}

package routepolicy

import "testing"

// Only the removal of a member lets a member act on themself (leaving an organization).
func TestOnlyMemberRemovalIsAMembersOwnToDo(t *testing.T) {
	for _, call := range []struct {
		method, path, user string
		want               bool
	}{
		{"DELETE", "/api/orgs/o/members/u1", "u1", true},
		{"DELETE", "/api/orgs/o/members/u2", "u1", false},
		{"DELETE", "/api/orgs/o/members/u1", "", false},
		{"PATCH", "/api/orgs/o/members/u1", "u1", false},
		{"DELETE", "/api/orgs/o/projects/p/members/u1", "u1", false},
		{"DELETE", "/api/orgs/o/iam/members/u1/policies/ViewerAccess", "u1", false},
	} {
		match, found := LookupMatch(call.method, call.path)
		if !found || match.NamesOneself(call.user) != call.want {
			t.Errorf("%s %s by %q: found %v, own = %v, want %v", call.method, call.path, call.user, found, !call.want, call.want)
		}
	}
}

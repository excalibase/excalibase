package decision

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// membersInput is a read of one project's members through its org, by a token.
func membersInput(t *testing.T, projectID string, caller Caller) Input {
	t.Helper()
	path := "/api/orgs/" + testOrg + "/projects/" + projectID + "/members/"
	match := matchOf(t, http.MethodGet, path)
	resource := resolveOf(t, newDirectory(), http.MethodGet, path)
	return Input{Row: match.Row, Method: http.MethodGet, Caller: caller, Resource: resource,
		Grants: grantsOf(domain.OrgRoleAdmin), GrantsOrgID: testOrg}
}

func boundTo(project, container string) Caller {
	return Caller{UserID: "usr-1", Restricted: true, BoundProjectID: project, BoundContainerID: container}
}

// A route that reads a project through its org takes the project under any
// spelling, so a token's binding is compared by the container it belongs to.
func TestOrgRouteNamingAProjectComparesTheBindingByContainer(t *testing.T) {
	for name, tc := range map[string]struct {
		project string
		caller  Caller
		allowed bool
	}{
		"bound to the project's container":                {testProject, boundTo(testProject, testProject), true},
		"bound to a database of the container, container": {testProject, boundTo(firstKey, testProject), true},
		"bound to another project's container":            {testProject, boundTo(otherProject, otherProject), false},
		"bound to a binding that could not be resolved":   {testProject, boundTo(firstKey, ""), false},
		"not bound at all":                                {testProject, Caller{UserID: "usr-1"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			got := Decide(membersInput(t, tc.project, tc.caller))
			if got.Allowed != tc.allowed {
				t.Fatalf("allowed = %v (%+v), want %v", got.Allowed, got, tc.allowed)
			}
			if !tc.allowed && (got.Status != http.StatusNotFound || got.Reason != ReasonOutsideBinding) {
				t.Fatalf("refused as %d %s, want 404 %s", got.Status, got.Reason, ReasonOutsideBinding)
			}
		})
	}
}

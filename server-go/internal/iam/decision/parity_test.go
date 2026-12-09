package decision

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// resourceFor is the resource a row's request resolves to, written by hand so
// the parity test does not depend on the resolver.
func resourceFor(row routepolicy.Row) Resource {
	switch row.Param {
	case routepolicy.ParamProject:
		return projectResourceFor(row)
	case routepolicy.ParamOrg:
		if strings.Contains(row.Pattern, "{projectId}") {
			return projectResourceFor(row)
		}
		return Resource{Kind: KindOrg, OrgID: testOrg, Name: "org"}
	}
	return Resource{Kind: KindNone}
}

// projectResourceFor is a project, and the site when the row's path names one.
func projectResourceFor(row routepolicy.Row) Resource {
	resource := Resource{Kind: KindProject, OrgID: testOrg, ProjectID: testProject, PathID: testProject, Name: "project/" + testProject}
	if strings.Contains(row.Pattern, "{siteId}") {
		resource.SiteID = testSite
	}
	return resource
}

func statusOf(e routepolicy.Expectation) int {
	switch e {
	case routepolicy.Deny401:
		return http.StatusUnauthorized
	case routepolicy.Deny403:
		return http.StatusForbidden
	case routepolicy.Deny404:
		return http.StatusNotFound
	}
	return 0
}

func inputFor(row routepolicy.Row, method string, p routepolicy.Principal) Input {
	resource := resourceFor(row)
	return Input{Row: row, Method: method, Caller: callerOf(p), Resource: resource, Grants: grantsOf(p.OrgRole), GrantsOrgID: resource.OrgID}
}

// Rows whose org comes from the request body are checked by the handler after
// the route gate has let them through, so the route table has no answer for
// the org rung; TestBodyOrgRowsAreDecidedInTheNamedOrg covers them.
func isBodyOrgRow(row routepolicy.Row) bool { return row.BodyOrgRole != "" }

// disagreement is "" when Decide agrees with the table for the cell, else why not.
func disagreement(row routepolicy.Row, method string, p routepolicy.Principal) (message string, asserted bool) {
	want := routepolicy.Expect(row, method, p)
	got := Decide(inputFor(row, method, p))
	switch {
	case want == routepolicy.Unasserted && got.Allowed:
		return "the table does not assert this cell and Decide allowed it", false
	case want == routepolicy.Unasserted:
		return "", false
	case want == routepolicy.Allow && !got.Allowed,
		want != routepolicy.Allow && (got.Allowed || got.Status != statusOf(want)):
		return fmt.Sprintf("Expect says %s, Decide says allowed=%v status=%d (%s)", want, got.Allowed, got.Status, got.Reason), true
	}
	return "", true
}

func TestDecideMatchesExpectForEveryRowAndPrincipal(t *testing.T) {
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	principals := everyPrincipal()
	checked := 0
	for key, row := range index {
		if isBodyOrgRow(row) {
			continue
		}
		for _, p := range principals {
			message, asserted := disagreement(row, key.Method, p)
			if message != "" {
				t.Fatalf("%s %s as %s: %s", key.Method, key.Pattern, p.Name, message)
			}
			if asserted {
				checked++
			}
		}
	}
	t.Logf("%d rows x %d principals: %d cells compared", len(index), len(principals), checked)
	if checked < len(index)*len(principals)/2 {
		t.Errorf("only %d cells compared; the principals or rows are not being enumerated", checked)
	}
}

func TestEveryPrincipalNameIsUnique(t *testing.T) {
	seen := map[string]bool{}
	var duplicates []string
	for _, p := range everyPrincipal() {
		if seen[p.Name] {
			duplicates = append(duplicates, p.Name)
		}
		seen[p.Name] = true
	}
	sort.Strings(duplicates)
	if len(duplicates) > 0 {
		t.Errorf("duplicate principals: %v", duplicates)
	}
}

// An org route that names a project is about that project: the parity cells
// for it are decided on a project resource, and refused for another org's.
func TestParityCoversOrgRoutesThatNameAProject(t *testing.T) {
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	rows := 0
	for key, row := range index {
		if row.Param != routepolicy.ParamOrg || !strings.Contains(row.Pattern, "{projectId}") {
			continue
		}
		rows++
		if resource := resourceFor(row); resource.Kind != KindProject || resource.ProjectID != testProject {
			t.Errorf("%s %s is decided on %+v", key.Method, key.Pattern, resource)
		}
		in := inputFor(row, key.Method, routepolicy.Principal{Name: "owner", OrgRole: "owner"})
		in.Resource.OrgID = "org-b"
		if got := Decide(in); got.Allowed {
			t.Errorf("%s %s allowed on a project of another org: %+v", key.Method, key.Pattern, got)
		}
	}
	if rows < 4 {
		t.Errorf("%d org rows name a project, expected at least 4", rows)
	}
}

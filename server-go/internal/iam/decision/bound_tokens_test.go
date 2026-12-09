package decision

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func deployInput(t *testing.T, caller Caller) Input {
	t.Helper()
	path := "/api/projects/" + firstKey + "/sites/site-1/deploy"
	match := matchOf(t, http.MethodPost, path)
	resource := resolveOf(t, newDirectory(), http.MethodPost, path)
	return Input{Row: match.Row, Method: http.MethodPost, Caller: caller, Resource: resource,
		Grants: grantsOf(domain.OrgRoleDeveloper), GrantsOrgID: testOrg}
}

func deployToken(project, site string) Caller {
	return Caller{UserID: "usr-1", Restricted: true, SiteDeployToken: true, BoundProjectID: project, BoundSiteID: site}
}

func TestADeployTokenReachesOnlyItsOwnSite(t *testing.T) {
	if got := Decide(deployInput(t, deployToken(firstKey, "site-1"))); !got.Allowed {
		t.Fatalf("its own site: %+v", got)
	}
	for name, caller := range map[string]Caller{
		"another site of the project": deployToken(firstKey, "site-2"),
		"a token bound to no site":    deployToken(firstKey, ""),
		"a token bound to no project": deployToken("", "site-1"),
		"another project":             deployToken("proj-other00001", "site-1"),
	} {
		if got := Decide(deployInput(t, caller)); got.Allowed {
			t.Errorf("%s was allowed: %+v", name, got)
		}
	}
}

func TestAMetricsKeyReachesOnlyItsOwnProject(t *testing.T) {
	path := "/api/projects/" + firstKey + "/metrics/"
	match := matchOf(t, http.MethodGet, path)
	resource := resolveOf(t, newDirectory(), http.MethodGet, path)
	decide := func(bound string) Decision {
		caller := Caller{UserID: "usr-1", Restricted: true, MetricsKey: true, BoundProjectID: bound}
		return Decide(Input{Row: match.Row, Method: http.MethodGet, Caller: caller, Resource: resource,
			Grants: grantsOf(domain.OrgRoleViewer), GrantsOrgID: testOrg})
	}
	if got := decide(firstKey); !got.Allowed {
		t.Fatalf("its own project: %+v", got)
	}
	for name, bound := range map[string]string{"bound to no project": "", "another project": "proj-other00001"} {
		if got := decide(bound); got.Allowed {
			t.Errorf("a metrics key %s was allowed: %+v", name, got)
		}
	}
}

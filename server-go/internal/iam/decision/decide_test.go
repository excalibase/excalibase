package decision

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

func sessionRow(action authz.Action) routepolicy.Row {
	return routepolicy.Row{Methods: []string{http.MethodGet}, Pattern: "/p/{projectId}", Auth: routepolicy.AuthSession,
		Action: action, Param: routepolicy.ParamProject}
}

func projectInput(row routepolicy.Row, grants ...iam.Grant) Input {
	return Input{Row: row, Method: http.MethodGet, Caller: Caller{UserID: "usr-1"},
		Resource: resourceFor(row), Grants: grants, GrantsOrgID: testOrg}
}

func customGrant(t *testing.T, id, document string) iam.Grant {
	t.Helper()
	doc, err := iam.ParseDocument([]byte(document))
	if err != nil {
		t.Fatal(err)
	}
	policy, err := iam.Compile(id, 1, doc)
	if err != nil {
		t.Fatal(err)
	}
	return iam.Grant{Policy: policy, Scope: iam.ScopeAll}
}

func TestAnEmptyInputIsADeny(t *testing.T) {
	if got := Decide(Input{}); got.Allowed {
		t.Errorf("zero input allowed: %+v", got)
	}
	if got := Decide(Input{Method: http.MethodGet, Caller: Caller{UserID: "usr-1"}}); got.Allowed {
		t.Errorf("a route with no auth class allowed: %+v", got)
	}
}

func TestDenyWinsOverAnAllowInAnotherPolicy(t *testing.T) {
	viewer := grantsOf(domain.OrgRoleViewer)[0]
	deny := customGrant(t, "pol-deny", `{"version":1,"statements":[{"effect":"deny","actions":["project:Get"],"resources":["*"]}]}`)
	row := sessionRow(authz.ProjectGet)
	if got := Decide(projectInput(row, viewer)); !got.Allowed {
		t.Fatalf("the viewer role alone: %+v", got)
	}
	for _, grants := range [][]iam.Grant{{viewer, deny}, {deny, viewer}} {
		got := Decide(projectInput(row, grants...))
		if got.Allowed || got.Status != http.StatusForbidden || got.Reason != ReasonExplicitDeny || got.Policy.PolicyID != "pol-deny" {
			t.Errorf("deny did not win: %+v", got)
		}
	}
}

func TestNoAllowIsADenyNotAMissingAnswer(t *testing.T) {
	other := customGrant(t, "pol-other", `{"version":1,"statements":[{"effect":"allow","actions":["app:List"],"resources":["*"]}]}`)
	got := Decide(projectInput(sessionRow(authz.ProjectGet), other))
	if got.Allowed || got.Status != http.StatusForbidden || got.Reason != ReasonNoAllow {
		t.Errorf("got %+v", got)
	}
}

func TestAnUnresolvedResourceIsADenyWhateverTheCallerHolds(t *testing.T) {
	owner := grantsOf(domain.OrgRoleOwner)
	for name, resource := range map[string]Resource{
		"zero":             {},
		"no org":           {Kind: KindProject, ProjectID: testProject, Name: "project/" + testProject},
		"no name":          {Kind: KindProject, OrgID: testOrg},
		"kind none":        {Kind: KindNone},
		"invalid name":     {Kind: KindProject, OrgID: testOrg, ProjectID: testProject, Name: "project/../x"},
		"unavailable":      {Unavailable: true},
		"unavailable kind": {Kind: KindProject, Unavailable: true, OrgID: testOrg, Name: "project/" + testProject},
	} {
		in := projectInput(sessionRow(authz.ProjectGet), owner...)
		in.Resource = resource
		if got := Decide(in); got.Allowed {
			t.Errorf("%s: allowed %+v", name, got)
		}
	}
}

func TestGrantsReadForAnotherOrgAreNeverUsed(t *testing.T) {
	in := projectInput(sessionRow(authz.ProjectGet), grantsOf(domain.OrgRoleOwner)...)
	in.GrantsOrgID = "org-b"
	if got := Decide(in); got.Allowed || got.Reason != ReasonGrantsOfAnotherOrg {
		t.Errorf("got %+v", got)
	}
	in.GrantsOrgID = ""
	if got := Decide(in); got.Allowed {
		t.Errorf("grants of no org were used: %+v", got)
	}
}

func TestAnInvalidGrantDeniesTheLot(t *testing.T) {
	in := projectInput(sessionRow(authz.ProjectGet), append(grantsOf(domain.OrgRoleOwner), iam.Grant{Scope: iam.ScopeAll})...)
	if got := Decide(in); got.Allowed || got.Reason != ReasonInvalidPolicyInput {
		t.Errorf("got %+v", got)
	}
}

func TestARouteWithNoActionRefusesAMember(t *testing.T) {
	in := projectInput(sessionRow(""), grantsOf(domain.OrgRoleOwner)...)
	if got := Decide(in); got.Allowed || got.Status != http.StatusForbidden || got.Reason != ReasonNoAction {
		t.Errorf("got %+v", got)
	}
}

func TestAnUnknownAuthClassIsRefused(t *testing.T) {
	row := sessionRow(authz.ProjectGet)
	row.Auth = "something-new"
	if got := Decide(projectInput(row, grantsOf(domain.OrgRoleOwner)...)); got.Allowed || got.Reason != ReasonUnknownAuthClass {
		t.Errorf("got %+v", got)
	}
}

func TestNoGrantsAreNeededOnARouteThatNamesNoTenant(t *testing.T) {
	row := routepolicy.Row{Methods: []string{http.MethodGet}, Pattern: "/me", Auth: routepolicy.AuthSession, Action: authz.Action("self:Get")}
	if got := Decide(Input{Row: row, Method: http.MethodGet, Caller: Caller{UserID: "usr-1"}, Resource: Resource{Kind: KindNone}}); !got.Allowed || got.Reason != ReasonNoTenant {
		t.Errorf("got %+v", got)
	}
}

// The org of a project-creating request is in its body, so the route table has
// no org rung to state; it is the rung the row names, in the org the body names.
func TestBodyOrgRowsAreDecidedInTheNamedOrg(t *testing.T) {
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	rows := 0
	for key, row := range index {
		if !isBodyOrgRow(row) {
			continue
		}
		rows++
		resource := Resource{Kind: KindOrg, OrgID: testOrg, Name: "org"}
		for _, role := range orgRoles {
			in := Input{Row: row, Method: key.Method, Caller: Caller{UserID: "usr-1"}, Resource: resource, Grants: grantsOf(role), GrantsOrgID: testOrg}
			got := Decide(in)
			reaches := roleReaches(role, row.BodyOrgRole)
			if got.Allowed != reaches {
				t.Errorf("%s as %q: allowed=%v want %v (%+v)", key, role, got.Allowed, reaches, got)
			}
			if role == "" && got.Status != http.StatusForbidden {
				t.Errorf("%s as a non-member: status %d, the handler says 403 whoever the caller is", key, got.Status)
			}
		}
	}
	if rows != 2 {
		t.Errorf("%d rows take their org from the body, the test was written for 2; check the new ones", rows)
	}
}

func TestACapabilityTokenIsNeverAnsweredByThePolicies(t *testing.T) {
	row := sessionRow(authz.ProjectGet)
	row.Capability = "projects:read"
	in := projectInput(row, grantsOf(domain.OrgRoleOwner)...)
	in.Caller = Caller{UserID: "svc-auth", PlatformAdmin: true, Capabilities: []string{"projects:read"}}
	if got := Decide(in); got.Allowed || !got.OutOfScope || got.Reason != ReasonCapabilityGate {
		t.Errorf("got %+v", got)
	}
	in.Method = http.MethodOptions
	if got := Decide(in); got.Allowed || !got.OutOfScope {
		t.Errorf("preflight: %+v", got)
	}
}

func TestASessionOnlyRouteRefusesAnyNarrowedCredential(t *testing.T) {
	row := sessionRow(authz.ProjectGet)
	row.SessionOnly = true
	for name, caller := range map[string]Caller{
		"narrowed": {UserID: "usr-1", Restricted: true},
		"legacy":   {UserID: "usr-1", NonSession: true},
	} {
		in := projectInput(row, grantsOf(domain.OrgRoleOwner)...)
		in.Caller = caller
		if got := Decide(in); got.Allowed || got.Status != http.StatusForbidden || got.Reason != ReasonSessionOnly {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestOnlyTheBootstrapTokenPassesABootstrapRow(t *testing.T) {
	row := sessionRow(authz.ProjectGet)
	row.Bootstrap, row.Capability = true, "service-tokens:manage"
	in := projectInput(row)
	in.Caller = Caller{UserID: "svc-auth", PlatformAdmin: true, Capabilities: []string{"vault:read"}}
	if got := Decide(in); got.Allowed || got.OutOfScope || got.Status != http.StatusForbidden {
		t.Errorf("another capability token: %+v", got)
	}
	in.Caller.Capabilities = []string{bootstrapCapa}
	if got := Decide(in); !got.Allowed {
		t.Errorf("the bootstrap token: %+v", got)
	}
}

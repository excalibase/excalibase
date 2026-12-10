package decision

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

const denyProjectDoc = `{"version":1,"statements":[{"effect":"deny","actions":["*"],"resources":["project/` + testProject + `","project/` + testProject + `/*"]}]}`

func orgRow(action authz.Action) routepolicy.Row {
	return routepolicy.Row{Methods: []string{http.MethodGet}, Pattern: "/o/{orgId}", Auth: routepolicy.AuthSession,
		Action: action, Param: routepolicy.ParamOrg}
}

// A caller a policy hides a project from is told what an id that is not there is told, for a read and a write.
func TestAPolicyRefusalOnAProjectTheCallerCannotSeeIsNotFound(t *testing.T) {
	owner := grantsOf(domain.OrgRoleOwner)
	hidden := append(owner, customGrant(t, "pol-hide", denyProjectDoc))
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		for _, action := range []authz.Action{authz.ProjectGet, authz.ProjectDelete, authz.DatabaseGetCredentials} {
			in := projectInput(sessionRow(action), hidden...)
			in.Method = method
			got := Decide(in)
			if got.Allowed || got.Status != http.StatusNotFound || got.Reason != ReasonExplicitDeny {
				t.Errorf("%s %s: got %+v", method, action, got)
			}
		}
	}
}

func TestANoAllowOnAProjectTheCallerCannotSeeIsNotFound(t *testing.T) {
	other := customGrant(t, "pol-other", `{"version":1,"statements":[{"effect":"allow","actions":["org:Get"],"resources":["*"]}]}`)
	got := Decide(projectInput(sessionRow(authz.ProjectDelete), other))
	if got.Allowed || got.Status != http.StatusNotFound || got.Reason != ReasonNoAllow {
		t.Errorf("got %+v", got)
	}
}

// Someone who can see the project keeps the 403 on what they may not do: they already know it exists.
func TestAPolicyRefusalOnAProjectTheCallerCanSeeStaysForbidden(t *testing.T) {
	deny := customGrant(t, "pol-nodelete", `{"version":1,"statements":[{"effect":"deny","actions":["project:Delete"],"resources":["*"]}]}`)
	got := Decide(projectInput(sessionRow(authz.ProjectDelete), append(grantsOf(domain.OrgRoleOwner), deny)...))
	if got.Allowed || got.Status != http.StatusForbidden || got.Reason != ReasonExplicitDeny {
		t.Errorf("got %+v", got)
	}
}

func TestAPolicyRefusalOnTheOrgStaysForbidden(t *testing.T) {
	deny := customGrant(t, "pol-noorg", `{"version":1,"statements":[{"effect":"deny","actions":["org:Update"],"resources":["*"]}]}`)
	in := projectInput(orgRow(authz.OrgUpdate), append(grantsOf(domain.OrgRoleOwner), deny)...)
	got := Decide(in)
	if got.Allowed || got.Status != http.StatusForbidden || got.Reason != ReasonExplicitDeny {
		t.Errorf("got %+v", got)
	}
}

// The read-only and no-action refusals answer a hidden project as not found too, or they would confirm it exists.
func TestEveryRefusalOnAHiddenProjectIsNotFound(t *testing.T) {
	hidden := append(grantsOf(domain.OrgRoleOwner), customGrant(t, "pol-hide", denyProjectDoc))
	secret := sessionRow(authz.DatabaseGetCredentials)
	secret.Discloses = routepolicy.Secret
	readOnly := projectInput(secret, hidden...)
	readOnly.Caller.ReadOnly = true
	noAction := projectInput(sessionRow(""), hidden...)
	for name, in := range map[string]Input{"read-only token on a secret": readOnly, "row with no action": noAction} {
		if got := Decide(in); got.Allowed || got.Status != http.StatusNotFound {
			t.Errorf("%s: got %+v", name, got)
		}
	}
	visible := projectInput(secret, grantsOf(domain.OrgRoleOwner)...)
	visible.Caller.ReadOnly = true
	if got := Decide(visible); got.Allowed || got.Status != http.StatusForbidden {
		t.Errorf("a read-only token on a project it can see keeps the 403: got %+v", got)
	}
}

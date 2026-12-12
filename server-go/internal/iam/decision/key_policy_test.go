package decision

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
)

const allowEverything = `{"version":1,"statements":[{"effect":"allow","actions":["*"],"resources":["*"]}]}`

// keyInput is a request made with an access key that carries a policy of keyOrg.
func keyInput(t *testing.T, action authz.Action, keyOrg, keyDocument string, principal ...iam.Grant) Input {
	t.Helper()
	in := projectInput(sessionRow(action), principal...)
	in.Caller.KeyPolicyOrgID = keyOrg
	in.KeyGrants = []iam.Grant{customGrant(t, "pol-key", keyDocument)}
	return in
}

func TestKeyPolicyWorksInItsOwnOrgOnly(t *testing.T) {
	owner := grantsOf(domain.OrgRoleOwner)
	if got := Decide(keyInput(t, authz.ProjectGet, testOrg, allowEverything, owner...)); !got.Allowed {
		t.Fatalf("a key in its own org: %+v", got)
	}
	got := Decide(keyInput(t, authz.ProjectGet, "org-elsewhere", allowEverything, owner...))
	if got.Allowed || got.Status != http.StatusNotFound || got.Reason != ReasonOutsideKeyOrg {
		t.Fatalf("a key of another org on an org its owner is in: %+v, want 404 %s", got, ReasonOutsideKeyOrg)
	}
}

func TestKeyNeverExceedsItsPrincipal(t *testing.T) {
	viewer := grantsOf(domain.OrgRoleViewer)
	got := Decide(keyInput(t, authz.ProjectDelete, testOrg, allowEverything, viewer...))
	if got.Allowed {
		t.Fatalf("a key that allows everything gave a viewer project:Delete: %+v", got)
	}
}

func TestKeyPolicyNarrowsItsPrincipal(t *testing.T) {
	owner := grantsOf(domain.OrgRoleOwner)
	getOnly := `{"version":1,"statements":[{"effect":"allow","actions":["project:Get"],"resources":["*"]}]}`
	if got := Decide(keyInput(t, authz.ProjectGet, testOrg, getOnly, owner...)); !got.Allowed {
		t.Fatalf("what both allow: %+v", got)
	}
	got := Decide(keyInput(t, authz.ProjectDelete, testOrg, getOnly, owner...))
	if got.Allowed || got.Status != http.StatusForbidden || got.Reason != ReasonNoAllow {
		t.Fatalf("an owner's key that allows only project:Get deleted the project: %+v", got)
	}
}

func TestKeyPolicyThatHidesTheProjectAnswers404(t *testing.T) {
	owner := grantsOf(domain.OrgRoleOwner)
	appOnly := `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["*"]}]}`
	if got := Decide(keyInput(t, authz.ProjectDelete, testOrg, appOnly, owner...)); got.Allowed || got.Status != http.StatusNotFound {
		t.Fatalf("a key that may not see the project was told it exists: %+v", got)
	}
}

func TestKeyPolicyThatWasNotReadIsADeny(t *testing.T) {
	in := keyInput(t, authz.ProjectGet, testOrg, allowEverything, grantsOf(domain.OrgRoleOwner)...)
	in.KeyGrants = nil
	if got := Decide(in); got.Allowed {
		t.Fatalf("a key whose policy was not read was allowed: %+v", got)
	}
}

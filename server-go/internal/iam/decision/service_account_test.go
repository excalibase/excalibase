package decision

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/iam"
)

const (
	accountID    = "sa-bot"
	accountOrg   = testOrg
	denyAppsDocs = `{"version":1,"statements":[{"effect":"deny","actions":["app:Deploy"],"resources":["*"]}]}`
)

// accountSource answers for a service account; attachments are kept per org so a read for the wrong org is seen.
type accountSource struct {
	fakeSource
	byAccount map[string][]iam.Attachment
	asked     []string
	failWith  error
}

func (a *accountSource) ServiceAccountAttachments(_ context.Context, orgID, id string) ([]iam.Attachment, error) {
	a.asked = append(a.asked, orgID+"/"+id)
	return a.byAccount[orgID+"/"+id], a.failWith
}

func accountHolding(attachments ...iam.Attachment) *accountSource {
	return &accountSource{
		fakeSource: fakeSource{docs: map[string]string{"pol-deny": denyAppsDocs}},
		byAccount:  map[string][]iam.Attachment{accountOrg + "/" + accountID: attachments},
	}
}

func decideForAccount(t *testing.T, dir Directory, source *accountSource, orgID, method, path string) Decision {
	t.Helper()
	decider := &AccountDecider{Directory: dir, Grants: source, Cache: iam.NewCache(0)}
	return decider.Decide(context.Background(), AccountRequest{Match: matchOf(t, method, path), Method: method, AccountID: accountID, OrgID: orgID})
}

var (
	deploy    = iam.Attachment{Managed: "DeveloperAccess", Scope: iam.ScopeAll}
	viewer    = iam.Attachment{Managed: "ViewerAccess", Scope: iam.ScopeAll}
	denyApps  = iam.Attachment{CustomID: "pol-deny", Version: 1, Scope: iam.ScopeAll, DenyBearing: true}
	servicesP = "/api/projects/" + testProject + "/services"
)

func TestAccountDeciderAllowsWhatItsPoliciesAllow(t *testing.T) {
	got := decideForAccount(t, newDirectory(), accountHolding(deploy), accountOrg, http.MethodPost, deployPath)
	if !got.Allowed || got.Action != "app:Deploy" {
		t.Errorf("got %+v", got)
	}
}

func TestAccountDeciderRefusesWhatNoPolicyAllows(t *testing.T) {
	got := decideForAccount(t, newDirectory(), accountHolding(viewer), accountOrg, http.MethodPost, deployPath)
	if got.Allowed || got.Status != http.StatusForbidden || got.Reason != ReasonNoAllow {
		t.Errorf("got %+v", got)
	}
	none := decideForAccount(t, newDirectory(), accountHolding(), accountOrg, http.MethodGet, servicesP)
	if none.Allowed || none.Status != http.StatusNotFound || none.Reason != ReasonNotAMember {
		t.Errorf("an account with no attachment: %+v", none)
	}
}

func TestAccountDeciderLetsADenyWin(t *testing.T) {
	got := decideForAccount(t, newDirectory(), accountHolding(deploy, denyApps), accountOrg, http.MethodPost, deployPath)
	if got.Allowed || got.Reason != ReasonExplicitDeny {
		t.Errorf("got %+v", got)
	}
}

func TestAccountDeciderRefusesAProjectOfAnotherOrgAsAnOutsiderIsRefused(t *testing.T) {
	foreign := "/api/projects/prj-bbbbbbbbbbbb/services"
	source := accountHolding(deploy)
	got := decideForAccount(t, newDirectory(), source, accountOrg, http.MethodGet, foreign)
	if got.Allowed || got.Status != http.StatusNotFound {
		t.Errorf("a project of another org: %+v", got)
	}
	for _, read := range source.asked {
		if read != accountOrg+"/"+accountID {
			t.Errorf("attachments were read for %s", read)
		}
	}
}

func TestAccountDeciderBindsTheAccountToItsOwnOrgWhateverTheAttachmentsSay(t *testing.T) {
	dir := newDirectory()
	source := accountHolding(deploy)
	source.byAccount["org-b/"+accountID] = []iam.Attachment{{Managed: "OwnerAccess", Scope: iam.ScopeAll}}
	got := decideForAccount(t, dir, source, accountOrg, http.MethodGet, "/api/projects/prj-bbbbbbbbbbbb/services")
	if got.Allowed {
		t.Errorf("an account of org-a read a project of org-b: %+v", got)
	}
}

func TestAccountDeciderRefusesProjectIdsThatDoNotResolveInEverySpelling(t *testing.T) {
	for _, id := range []string{"prj-qqqqqqqqqqqq", "prj-dddddddddddd", "db-nothere", "proj-keyofdeleted", "", "a%2Fb", "prj-aaaaaaaaaaaa%2e"} {
		got := decideForAccount(t, newDirectory(), accountHolding(deploy), accountOrg, http.MethodGet, "/api/projects/"+id+"/services")
		if got.Allowed {
			t.Errorf("%q was allowed: %+v", id, got)
		}
	}
}

func TestAccountDeciderHoldsADenyUnderEachIdSpelling(t *testing.T) {
	for _, id := range firstSpellings {
		got := decideForAccount(t, newDirectory(), accountHolding(deploy, denyApps), accountOrg, http.MethodPost, "/api/projects/"+id+"/apps/app-1/deploy")
		if got.Allowed || got.Reason != ReasonExplicitDeny {
			t.Errorf("%s: %+v", id, got)
		}
	}
}

func TestAccountDeciderFailsClosedOnAnyError(t *testing.T) {
	failing := accountHolding(deploy)
	failing.failWith = errors.New("pool exhausted")
	got := decideForAccount(t, newDirectory(), failing, accountOrg, http.MethodGet, servicesP)
	if got.Allowed || got.Status != http.StatusServiceUnavailable || got.Reason != ReasonGrantsUnavailable {
		t.Errorf("unreadable attachments: %+v", got)
	}
	dir := newDirectory()
	dir.failWith = errors.New("pool exhausted")
	got = decideForAccount(t, dir, accountHolding(deploy), accountOrg, http.MethodGet, servicesP)
	if got.Allowed || got.Status != http.StatusServiceUnavailable {
		t.Errorf("unreadable directory: %+v", got)
	}
	missing := accountHolding(iam.Attachment{Managed: "RootAccess", Scope: iam.ScopeAll})
	if got := decideForAccount(t, newDirectory(), missing, accountOrg, http.MethodGet, servicesP); got.Allowed {
		t.Errorf("an unknown managed policy: %+v", got)
	}
}

func TestAccountDeciderRefusesARowThatDoesNotSayYesAndAnAccountWithoutAnOrg(t *testing.T) {
	notMarked := "/api/projects/" + testProject + "/apps/app-1/deploys/d-1/promote"
	if got := decideForAccount(t, newDirectory(), accountHolding(deploy), accountOrg, http.MethodPost, notMarked); got.Allowed || got.Status != http.StatusForbidden {
		t.Errorf("a route not in the v1 set: %+v", got)
	}
	if got := decideForAccount(t, newDirectory(), accountHolding(deploy), "", http.MethodGet, servicesP); got.Allowed {
		t.Errorf("an account with no org: %+v", got)
	}
}

func TestAccountDeciderAnswersARouteWithoutATenantWithoutReadingGrants(t *testing.T) {
	source := accountHolding()
	got := decideForAccount(t, newDirectory(), source, accountOrg, http.MethodGet, "/api/postgres/catalog")
	if !got.Allowed || got.Reason != ReasonNoTenant || len(source.asked) != 0 {
		t.Errorf("got %+v, reads %v", got, source.asked)
	}
}

func TestAccountDeciderNeedsItsStores(t *testing.T) {
	decider := &AccountDecider{}
	got := decider.Decide(context.Background(), AccountRequest{Match: matchOf(t, http.MethodGet, servicesP), Method: http.MethodGet, AccountID: accountID, OrgID: accountOrg})
	if got.Allowed {
		t.Errorf("a decider with no stores allowed: %+v", got)
	}
}

//go:build integration

package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/go-chi/chi/v5"
)

const (
	iamAppGet      = `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["*"]}]}`
	iamSelfGet     = `{"version":1,"statements":[{"effect":"allow","actions":["self:Get"],"resources":["*"]}]}`
	iamDeployDeny  = `{"version":1,"statements":[{"effect":"deny","actions":["app:Deploy"],"resources":["*"]}]}`
	iamScopeAll    = `"scope":"*"`
	iamPoliciesDir = "/iam/policies/"
	iamMembersDir  = "/iam/members/"
)

var (
	testDaveID  = testutil.FixtureToken("dave-id")
	testErinID  = testutil.FixtureToken("erin-id")
	testFrankID = testutil.FixtureToken("frank-id")
)

// iamOrg is an org owned by alice, with bob as Admin, dave as Developer and erin as Viewer. Frank has an account
// and never accepted an invite.
type iamOrg struct {
	t     *testing.T
	r     chi.Router
	store *pgstore.Store
	id    string
}

func newIAMOrg(t *testing.T) *iamOrg {
	t.Helper()
	r, store := setupOrgRouter(t)
	w := orgRequest(r, "POST", testOrgsPath, `{"name":"Iam","slug":"iam"}`, testAliceID)
	if w.Code != http.StatusCreated {
		t.Fatalf("create org: %d %s", w.Code, w.Body.String())
	}
	var org domain.Org
	if err := json.NewDecoder(w.Body).Decode(&org); err != nil {
		t.Fatal(err)
	}
	verifiedAt := time.Now()
	for _, id := range []string{testDaveID, testErinID, testFrankID} {
		if err := store.CreateUser(t.Context(), &domain.User{ID: id, Username: id, Email: id + "@test.com",
			PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true, EmailVerifiedAt: &verifiedAt}); err != nil {
			t.Fatal(err)
		}
	}
	joinOrg(t, r, org.ID, testBobID, domain.OrgRoleAdmin, testAliceID)
	joinOrg(t, r, org.ID, testDaveID, domain.OrgRoleDeveloper, testAliceID)
	joinOrg(t, r, org.ID, testErinID, domain.OrgRoleViewer, testAliceID)
	return &iamOrg{t: t, r: r, store: store, id: org.ID}
}

func (o *iamOrg) call(method, path, body, as string) *httptest.ResponseRecorder {
	return orgRequest(o.r, method, testOrgsSlash+o.id+path, body, as)
}

func (o *iamOrg) createPolicy(name, document, as string) string {
	o.t.Helper()
	w := o.call("POST", iamPoliciesDir, `{"name":"`+name+`","document":`+document+`}`, as)
	if w.Code != http.StatusCreated {
		o.t.Fatalf("create %s: %d %s", name, w.Code, w.Body.String())
	}
	var created struct{ ID string }
	if err := json.NewDecoder(w.Body).Decode(&created); err != nil {
		o.t.Fatal(err)
	}
	return created.ID
}

func (o *iamOrg) attach(user, policy, scope, as string) *httptest.ResponseRecorder {
	return o.call("POST", iamMembersDir+user+"/policies/", `{"policy":"`+policy+`","scope":"`+scope+`"}`, as)
}

func (o *iamOrg) detach(user, policy, as string) *httptest.ResponseRecorder {
	return o.call("DELETE", iamMembersDir+user+"/policies/"+policy+"?scope=*", "", as)
}

func wantCode(t *testing.T, what string, got *httptest.ResponseRecorder, want int) {
	t.Helper()
	if got.Code != want {
		t.Errorf("%s = %d %s, want %d", what, got.Code, strings.TrimSpace(got.Body.String()), want)
	}
}

func TestIAMPolicyWritesNeedTheAction(t *testing.T) {
	o := newIAMOrg(t)
	body := `{"name":"p","document":` + iamAppGet + `}`
	wantCode(t, "create by a viewer", o.call("POST", iamPoliciesDir, body, testErinID), http.StatusForbidden)
	wantCode(t, "create by a developer", o.call("POST", iamPoliciesDir, body, testDaveID), http.StatusForbidden)
	wantCode(t, "create by someone outside the org", o.call("POST", iamPoliciesDir, body, testFrankID), http.StatusNotFound)
	wantCode(t, "create by an admin", o.call("POST", iamPoliciesDir, body, testBobID), http.StatusCreated)
	wantCode(t, "list by a developer", o.call("GET", iamPoliciesDir, "", testDaveID), http.StatusForbidden)
	wantCode(t, "list by an admin", o.call("GET", iamPoliciesDir, "", testBobID), http.StatusOK)
}

func TestManagedPoliciesAreReadOnly(t *testing.T) {
	o := newIAMOrg(t)
	wantCode(t, "read a built-in policy", o.call("GET", iamPoliciesDir+"ViewerAccess", "", testAliceID), http.StatusOK)
	wantCode(t, "edit a built-in policy", o.call("PUT", iamPoliciesDir+"ViewerAccess", `{"document":`+iamAppGet+`}`, testAliceID), http.StatusForbidden)
	wantCode(t, "delete a built-in policy", o.call("DELETE", iamPoliciesDir+"AdminAccess", "", testAliceID), http.StatusForbidden)
}

func TestAnAdminCannotGiveMoreThanTheyHoldThroughTheAPI(t *testing.T) {
	o := newIAMOrg(t)
	beyond := o.createPolicy("beyond", iamSelfGet, testAliceID)
	w := o.attach(testDaveID, beyond, "*", testBobID)
	wantCode(t, "admin attaches what they do not hold", w, http.StatusForbidden)
	if !strings.Contains(w.Body.String(), "do not hold") {
		t.Errorf("the refusal does not say why: %s", w.Body.String())
	}
	wantCode(t, "admin attaches it to themselves", o.attach(testBobID, beyond, "*", testBobID), http.StatusForbidden)
	wantCode(t, "admin creates it", o.call("POST", iamPoliciesDir, `{"name":"mine","document":`+iamSelfGet+`}`, testBobID), http.StatusForbidden)
	wantCode(t, "developer attaches", o.attach(testErinID, beyond, "*", testDaveID), http.StatusForbidden)
	wantCode(t, "owner attaches", o.attach(testDaveID, beyond, "*", testAliceID), http.StatusNoContent)
}

func TestOwnerLevelAccessIsGivenOnlyByAnOwner(t *testing.T) {
	o := newIAMOrg(t)
	wantCode(t, "admin gives OwnerAccess", o.attach(testDaveID, "OwnerAccess", "*", testBobID), http.StatusForbidden)
	wantCode(t, "admin gives OwnerAccess to themselves", o.attach(testBobID, "OwnerAccess", "*", testBobID), http.StatusForbidden)
	wantCode(t, "owner gives OwnerAccess", o.attach(testDaveID, "OwnerAccess", "*", testAliceID), http.StatusNoContent)
	wantCode(t, "admin takes OwnerAccess away", o.detach(testDaveID, "OwnerAccess", testBobID), http.StatusForbidden)
}

// Whoever holds a deny holds attachments only, and until the routes read membership from them (the enforcement
// work) that person is no member to the handler: the store's own check of self-removal is pinned in its tests.
func TestAPersonGivenADenyLeavesTheMemberRoutesUntilEnforcementReadsAttachments(t *testing.T) {
	o := newIAMOrg(t)
	deny := o.createPolicy("denier", iamDeployDeny, testAliceID)
	wantCode(t, "owner denies the admin", o.attach(testBobID, deny, "*", testAliceID), http.StatusNoContent)
	wantCode(t, "a denied admin calls the route", o.detach(testBobID, deny, testBobID), http.StatusNotFound)
	wantCode(t, "owner lifts the deny", o.detach(testBobID, deny, testAliceID), http.StatusNoContent)
}

func TestAttachingToSomeoneWhoNeverAcceptedIsAnUnknownMember(t *testing.T) {
	o := newIAMOrg(t)
	wantCode(t, "managed policy to a non-member", o.attach(testFrankID, "ViewerAccess", "*", testAliceID), http.StatusNotFound)
	wantCode(t, "list a non-member's policies", o.call("GET", iamMembersDir+testFrankID+"/policies/", "", testAliceID), http.StatusNotFound)
}

func TestAcceptingAnInviteKeepsTheDenyOfSomeoneWhoAlreadyHoldsOne(t *testing.T) {
	o := newIAMOrg(t)
	deny := o.createPolicy("denier", iamDeployDeny, testAliceID)
	wantCode(t, "owner denies dave", o.attach(testDaveID, deny, "*", testAliceID), http.StatusNoContent)
	invite := orgRequest(o.r, "POST", testOrgsSlash+o.id+testMembersPath, `{"userId":"`+testDaveID+`","role":"viewer"}`, testAliceID)
	if invite.Code != http.StatusCreated {
		t.Fatalf("invite: %d %s", invite.Code, invite.Body.String())
	}
	var link struct {
		InviteLink string `json:"inviteLink"`
	}
	if err := json.Unmarshal(invite.Body.Bytes(), &link); err != nil {
		t.Fatal(err)
	}
	token := link.InviteLink[strings.Index(link.InviteLink, "invite=")+len("invite="):]
	wantCode(t, "accept by someone who holds attachments", orgRequest(o.r, "POST", testOrgsSlash+"invites/accept", `{"token":"`+token+`"}`, testDaveID), http.StatusConflict)
	held := o.call("GET", iamMembersDir+testDaveID+"/policies/", "", testAliceID)
	if !strings.Contains(held.Body.String(), deny) {
		t.Fatalf("the deny is gone after accepting: %s", held.Body.String())
	}
}

func TestHoldersOfAPolicyAreListedAndAHeldPolicyIsNotDeleted(t *testing.T) {
	o := newIAMOrg(t)
	policy := o.createPolicy("plain", iamAppGet, testAliceID)
	wantCode(t, "attach", o.attach(testDaveID, policy, "*", testAliceID), http.StatusNoContent)
	holders := o.call("GET", iamPoliciesDir+policy+"/holders", "", testBobID)
	wantCode(t, "list holders", holders, http.StatusOK)
	if !strings.Contains(holders.Body.String(), testDaveID) {
		t.Errorf("holders = %s", holders.Body.String())
	}
	wantCode(t, "delete a held policy", o.call("DELETE", iamPoliciesDir+policy, "", testAliceID), http.StatusConflict)
	wantCode(t, "detach", o.detach(testDaveID, policy, testAliceID), http.StatusNoContent)
	wantCode(t, "delete once free", o.call("DELETE", iamPoliciesDir+policy, "", testAliceID), http.StatusNoContent)
	wantCode(t, "holders of an unknown policy", o.call("GET", iamPoliciesDir+"pol-nothere/holders", "", testAliceID), http.StatusNotFound)
}

func TestAnUnknownProjectInAPolicyIsRefusedAtWrite(t *testing.T) {
	o := newIAMOrg(t)
	doc := `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["project/prj-bcdefghijklm/*"]}]}`
	wantCode(t, "policy naming a project that is not there", o.call("POST", iamPoliciesDir, `{"name":"x","document":`+doc+`}`, testAliceID), http.StatusBadRequest)
	wantCode(t, "scope naming a project that is not there", o.attach(testDaveID, "ViewerAccess", "project/prj-bcdefghijklm", testAliceID), http.StatusBadRequest)
}

func TestADocumentOverTheResourceCapIsRefusedAtWrite(t *testing.T) {
	o := newIAMOrg(t)
	names := make([]string, 0, iam.MaxResourcesPerStatement+1)
	for i := 0; i <= iam.MaxResourcesPerStatement; i++ {
		names = append(names, fmt.Sprintf(`"project/prj-bcdefghijklm/app/a%d"`, i))
	}
	doc := `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":[` + strings.Join(names, ",") + `]}]}`
	wantCode(t, "create over the cap", o.call("POST", iamPoliciesDir, `{"name":"big","document":`+doc+`}`, testAliceID), http.StatusBadRequest)
	policy := o.createPolicy("plain", iamAppGet, testAliceID)
	wantCode(t, "edit over the cap", o.call("PUT", iamPoliciesDir+policy, `{"document":`+doc+`}`, testAliceID), http.StatusBadRequest)
}

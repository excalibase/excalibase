//go:build integration

package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

func (o *iamOrg) listedRoles() map[string]string {
	o.t.Helper()
	w := o.call("GET", testMembersPath, "", testAliceID)
	wantCode(o.t, "list members", w, http.StatusOK)
	var members []*domain.OrgMember
	if err := json.NewDecoder(w.Body).Decode(&members); err != nil {
		o.t.Fatal(err)
	}
	roles := map[string]string{}
	for _, member := range members {
		if _, twice := roles[member.UserID]; twice {
			o.t.Fatalf("%s is listed twice", member.UserID)
		}
		if member.Email == "" || member.Username == "" {
			o.t.Fatalf("%s is listed without a name: %+v", member.UserID, member)
		}
		roles[member.UserID] = member.Role
	}
	return roles
}

func (o *iamOrg) remove(user, as string) int {
	return o.call("DELETE", testMembersSlash+user, "", as).Code
}

func (o *iamOrg) heldCount(user string) int {
	o.t.Helper()
	holders := 0
	for _, ref := range []string{"OwnerAccess", "AdminAccess", "DeveloperAccess", "ViewerAccess"} {
		w := o.call("GET", iamPoliciesDir+ref+"/holders", "", testAliceID)
		var body struct {
			Holders []struct{ ID string } `json:"holders"`
		}
		if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
			o.t.Fatal(err)
		}
		for _, holder := range body.Holders {
			if holder.ID == user {
				holders++
			}
		}
	}
	rowless, err := o.store.ListRowlessPrincipals(o.t.Context(), o.id)
	if err != nil {
		o.t.Fatal(err)
	}
	for _, person := range rowless {
		if person.UserID == user {
			holders += person.Attachments
		}
	}
	return holders
}

// projectScopeFor makes a project of the org and returns its scope and prj- id.
func (o *iamOrg) projectScopeFor(database string) (string, string) {
	o.t.Helper()
	if err := o.store.Create(&domain.DatabaseInstance{ProjectID: database, OrgID: o.id, OwnerID: testAliceID,
		DBType: domain.PostgreSQL, Tier: domain.Free, Status: "ACTIVE"}); err != nil {
		o.t.Fatal(err)
	}
	project, err := o.store.ProjectForDatabase(o.t.Context(), database)
	if err != nil {
		o.t.Fatal(err)
	}
	return "project/" + project.ID, project.ID
}

// scopedOnly leaves dave with DeveloperAccess on one project and nothing org-wide, and returns that project's
// database id.
func (o *iamOrg) scopedOnly() string {
	o.t.Helper()
	const database = "proj-scoped"
	scope, _ := o.projectScopeFor(database)
	wantCode(o.t, "attach at a project", o.attach(testDaveID, "DeveloperAccess", scope, testAliceID), http.StatusNoContent)
	wantCode(o.t, "detach the org-wide role", o.detach(testDaveID, "DeveloperAccess", testAliceID), http.StatusNoContent)
	return database
}

// denied leaves the person an org-wide role beside a deny, which takes their member row away.
func (o *iamOrg) denied(user string) string {
	o.t.Helper()
	deny := o.createPolicy("denier", iamDeployDeny, testAliceID)
	wantCode(o.t, "attach the deny", o.attach(user, deny, "*", testAliceID), http.StatusNoContent)
	return deny
}

func (o *iamOrg) mayRunSQL(user, project string) bool {
	gate := enforce.New(enforce.Options{Directory: o.store, Grants: o.store})
	var standing policyctx.Standing = gate.ForProject(o.t.Context(), user, project)
	return standing.May(authz.SchemaRunSQL)
}

func TestPeopleWithoutAMemberRowAreListedAsCustom(t *testing.T) {
	o := newIAMOrg(t)
	o.scopedOnly()
	own := o.createPolicy("own", iamAppGet, testAliceID)
	wantCode(t, "attach a custom policy", o.attach(testErinID, own, "*", testAliceID), http.StatusNoContent)
	wantCode(t, "detach the role", o.detach(testErinID, "ViewerAccess", testAliceID), http.StatusNoContent)
	o.denied(testBobID)

	roles := o.listedRoles()
	want := map[string]string{testAliceID: "owner", testBobID: "custom", testDaveID: "custom", testErinID: "custom"}
	if len(roles) != len(want) {
		t.Fatalf("listed %v", roles)
	}
	for user, role := range want {
		if roles[user] != role {
			t.Errorf("%s is listed as %q, want %q", user, roles[user], role)
		}
	}
	wantCode(t, "a role change of someone without a row", o.call("PATCH", testMembersSlash+testDaveID, `{"role":"viewer"}`, testAliceID), http.StatusNotFound)
}

func TestRemovingSomeoneWithoutAMemberRowTakesEverything(t *testing.T) {
	o := newIAMOrg(t)
	project := o.scopedOnly()
	policy := o.createPolicy("deploy-only", iamAppGet, testAliceID)
	key, err := auth.GenerateAccessKey()
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	if err := o.store.CreateToken(credgen.Unchecked(t.Context()), &domain.AccessToken{
		TokenHash: key.KeyID, TokenPrefix: key.KeyID, KeyID: key.KeyID, UserID: testDaveID, Name: "deploy",
		SecretHash: auth.HashPolicyKeySecret(key.Secret), ExpiresAt: &expires, PolicyRef: policy, PolicyOrgID: o.id,
	}); err != nil {
		t.Fatal(err)
	}
	if !o.mayRunSQL(testDaveID, project) {
		t.Fatal("the scoped developer cannot run SQL before the removal")
	}

	if code := o.remove(testDaveID, testBobID); code != http.StatusOK {
		t.Fatalf("remove = %d", code)
	}
	if held := o.heldCount(testDaveID); held != 0 {
		t.Errorf("%d attachments are left", held)
	}
	if o.mayRunSQL(testDaveID, project) {
		t.Error("a removed person may still run SQL")
	}
	token, err := o.store.FindByAccessKeyID(t.Context(), key.KeyID)
	if err != nil || token == nil || token.Status != "revoked" {
		t.Errorf("their access key is not revoked: %+v %v", token, err)
	}
	if _, listed := o.listedRoles()[testDaveID]; listed {
		t.Error("still listed")
	}
	if code := o.remove(testDaveID, testBobID); code != http.StatusNotFound {
		t.Errorf("a second removal = %d", code)
	}
}

func TestRemovingSomeoneWithoutAMemberRowKeepsTheOwnerRules(t *testing.T) {
	o := newIAMOrg(t)
	wantCode(t, "make dave an owner", o.attach(testDaveID, "OwnerAccess", "*", testAliceID), http.StatusNoContent)
	o.denied(testDaveID)
	if role := o.listedRoles()[testDaveID]; role != "custom" {
		t.Fatalf("a denied owner is listed as %q", role)
	}
	if code := o.remove(testDaveID, testBobID); code != http.StatusForbidden {
		t.Errorf("an admin removes a denied owner = %d", code)
	}
	if code := o.remove(testDaveID, testErinID); code != http.StatusForbidden {
		t.Errorf("a viewer removes = %d", code)
	}
	if code := o.remove(testAliceID, testBobID); code != http.StatusConflict {
		t.Errorf("an admin removes the accountable owner = %d", code)
	}
	if code := o.remove(testDaveID, testAliceID); code != http.StatusOK {
		t.Errorf("an owner removes a denied owner = %d", code)
	}
}

func TestRemovingNobodyAnswersTheSameFor404(t *testing.T) {
	o := newIAMOrg(t)
	w := orgRequest(o.r, "POST", testOrgsPath, `{"name":"Other","slug":"other"}`, testFrankID)
	wantCode(t, "a second org", w, http.StatusCreated)
	var bodies []string
	for _, who := range []string{testFrankID, "no-such-user"} {
		answer := o.call("DELETE", testMembersSlash+who, "", testAliceID)
		wantCode(t, "remove "+who, answer, http.StatusNotFound)
		bodies = append(bodies, answer.Body.String())
	}
	if bodies[0] != bodies[1] {
		t.Errorf("the answers differ: %q and %q", bodies[0], bodies[1])
	}
}

func TestRemovingSomeoneWithoutARowFromASuspendedOrgIsRefused(t *testing.T) {
	o := newIAMOrg(t)
	o.scopedOnly()
	r := suspendedOrgRouter(t, o)
	wantCode(t, "remove in a suspended org", orgRequest(r, "DELETE", testOrgsSlash+o.id+testMembersSlash+testDaveID, "", testAliceID), http.StatusForbidden)
	if o.heldCount(testDaveID) == 0 {
		t.Error("a suspended org lost an attachment")
	}
}

func TestRemovingSomeoneWithADenyIsForAnOwner(t *testing.T) {
	o := newIAMOrg(t)
	deny := o.denied(testDaveID)
	before := o.heldCount(testDaveID)

	refused := o.call("DELETE", testMembersSlash+testDaveID, "", testBobID)
	wantCode(t, "an admin removes someone holding a deny", refused, http.StatusForbidden)
	if !strings.Contains(refused.Body.String(), "ask an owner") {
		t.Errorf("the refusal does not say what to do: %s", refused.Body.String())
	}
	// Inviting them again is the other half of getting rid of the deny: they are still here, so it gives nothing.
	invite := orgRequest(o.r, "POST", testOrgsSlash+o.id+testMembersPath, `{"userId":"`+testDaveID+`","role":"admin"}`, testBobID)
	wantCode(t, "invite", invite, http.StatusCreated)
	var link struct {
		InviteLink string `json:"inviteLink"`
	}
	if err := json.Unmarshal(invite.Body.Bytes(), &link); err != nil {
		t.Fatal(err)
	}
	token := link.InviteLink[strings.Index(link.InviteLink, "invite=")+len("invite="):]
	wantCode(t, "accept", orgRequest(o.r, "POST", testOrgsSlash+"invites/accept", `{"token":"`+token+`"}`, testDaveID), http.StatusConflict)
	held := o.call("GET", iamMembersDir+testDaveID+"/policies/", "", testAliceID)
	if o.heldCount(testDaveID) != before || !strings.Contains(held.Body.String(), deny) || strings.Contains(held.Body.String(), "AdminAccess") {
		t.Fatalf("what they hold changed: %s", held.Body.String())
	}

	wantCode(t, "an admin removes someone without a deny", o.call("DELETE", testMembersSlash+testErinID, "", testBobID), http.StatusOK)
	wantCode(t, "an owner removes someone holding a deny", o.call("DELETE", testMembersSlash+testDaveID, "", testAliceID), http.StatusOK)
	if held := o.heldCount(testDaveID); held != 0 {
		t.Errorf("%d attachments are left", held)
	}
}

// A removal and an attach at the same moment: whichever runs first, nothing is left behind.
func TestRemovalAgainstAnAttachAtTheSameMomentLeavesNothing(t *testing.T) {
	o := newIAMOrg(t)
	scope, _ := o.projectScopeFor("proj-race")
	for i := range 10 {
		joinIfGone(t, o, testDaveID)
		wantCode(t, "attach", o.attach(testDaveID, "ViewerAccess", scope, testAliceID), http.StatusNoContent)
		wantCode(t, "detach", o.detach(testDaveID, "DeveloperAccess", testAliceID), http.StatusNoContent)
		var both sync.WaitGroup
		var removed, attached int
		both.Add(2)
		go func() { defer both.Done(); removed = o.remove(testDaveID, testAliceID) }()
		go func() {
			defer both.Done()
			attached = o.attach(testDaveID, "AdminAccess", "*", testAliceID).Code
		}()
		both.Wait()
		if removed != http.StatusOK || (attached != http.StatusNoContent && attached != http.StatusNotFound) {
			t.Fatalf("round %d: remove %d, attach %d", i, removed, attached)
		}
		if held := o.heldCount(testDaveID); held != 0 {
			t.Fatalf("round %d: %d attachments are left", i, held)
		}
	}
}

// suspendedOrgRouter serves the same store with the org's owner suspended.
func suspendedOrgRouter(t *testing.T, o *iamOrg) chi.Router {
	t.Helper()
	h := NewOrgHandler(o.store, o.store)
	h.SetOrgGuard(suspendedOrgGuard(o.id))
	r := chi.NewRouter()
	r.Route(testOrgsPath, func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user := &domain.User{ID: r.Header.Get("X-Test-User"), Role: "user", Active: true}
				next.ServeHTTP(w, r.WithContext(auth.SetUser(r.Context(), user)))
			})
		})
		h.Routes(r, true)
	})
	return r
}

func joinIfGone(t *testing.T, o *iamOrg, user string) {
	t.Helper()
	if _, listed := o.listedRoles()[user]; !listed {
		joinOrg(t, o.r, o.id, user, domain.OrgRoleDeveloper, testAliceID)
	}
}

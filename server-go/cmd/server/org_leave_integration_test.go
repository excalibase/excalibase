//go:build integration

package main

// A member leaves an organization on their own (EXC-1374): the real router, the enforcing gate and a real database.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

const handOverFirst = "transfer ownership first"

type leaveOrg struct {
	*pgWorld
	id    string
	owner *pgPerson
}

func newLeaveOrg(t *testing.T) leaveOrg {
	t.Helper()
	world := newPGWorld(t)
	// The policy and service account routes, which the shared world leaves out.
	deps := world.deps()
	deps.iamHandler = newIAMHandler(world.store)
	world.router = buildRouter(config.AppConfig{DeploymentMode: "cloud", AppHostingEnabled: true}, world.store, world.store, deps)
	owner := world.signUp("accountable")
	return leaveOrg{pgWorld: world, id: world.createOrg(owner, "team"), owner: owner}
}

func (o leaveOrg) member(name, role string) *pgPerson {
	o.t.Helper()
	person := o.signUp(name)
	if role != "owner" {
		o.join(o.id, o.owner, person, role)
		return person
	}
	// An invite never makes an Owner; a role change does not either.
	o.join(o.id, o.owner, person, "admin")
	change := storage.MemberChange{OrgID: o.id, ActorID: o.owner.id, UserID: person.id}
	if err := o.store.UpdateOrgMemberRole(credgen.Unchecked(context.Background()), change, "owner"); err != nil {
		o.t.Fatal(err)
	}
	return person
}

// custom is a person with no org-wide role who holds owner access on one project.
func (o leaveOrg) custom(name string) *pgPerson {
	o.t.Helper()
	person := o.member(name, "viewer")
	o.project(o.owner, o.id, "shop")
	var container string
	if err := o.store.DB().QueryRow(`SELECT id FROM projects WHERE org_id = $1 LIMIT 1`, o.id).Scan(&container); err != nil {
		o.t.Fatal(err)
	}
	change := func(policy, scope string) storage.AttachmentChange {
		return storage.AttachmentChange{MemberChange: storage.MemberChange{OrgID: o.id, ActorID: o.owner.id, UserID: person.id},
			Policy: storage.PolicyRef{Managed: policy}, Scope: scope}
	}
	if err := o.store.AttachPolicy(credgen.Unchecked(context.Background()), change("OwnerAccess", "project/"+container)); err != nil {
		o.t.Fatal(err)
	}
	if err := o.store.DetachPolicy(credgen.Unchecked(context.Background()), change("ViewerAccess", "*")); err != nil {
		o.t.Fatal(err)
	}
	return person
}

func (o leaveOrg) leave(token string, person *pgPerson) (int, string) {
	o.t.Helper()
	return o.call(token, http.MethodDelete, "/api/orgs/"+o.id+"/members/"+person.id, "")
}

func (o leaveOrg) listed(person *pgPerson) bool {
	o.t.Helper()
	code, body := o.call(person.session, http.MethodGet, "/api/orgs/", "")
	if code != http.StatusOK {
		o.t.Fatalf("list orgs: %d %s", code, body)
	}
	return strings.Contains(body, o.id)
}

func (o leaveOrg) holdsSomething(person *pgPerson) bool {
	o.t.Helper()
	var rows int
	err := o.store.DB().QueryRow(`SELECT (SELECT count(*) FROM org_members WHERE org_id = $1 AND user_id = $2)
		+ (SELECT count(*) FROM iam_attachments WHERE org_id = $1 AND user_id = $2)`, o.id, person.id).Scan(&rows)
	if err != nil {
		o.t.Fatal(err)
	}
	return rows > 0
}

func TestEveryRoleButTheAccountableOwnerCanLeaveAnOrganization(t *testing.T) {
	for _, role := range []string{"owner", "admin", "developer", "viewer", "custom"} {
		t.Run(role, func(t *testing.T) {
			org := newLeaveOrg(t)
			person := org.holder("leaver", role)
			key := org.token(person, map[string]any{})
			if !org.listed(person) {
				t.Fatal("not in the organization before leaving")
			}
			if code, body := org.leave(person.session, person); code != http.StatusOK {
				t.Fatalf("leave: %d %s", code, body)
			}
			if org.holdsSomething(person) || org.listed(person) {
				t.Error("still holds something in the organization")
			}
			org.assertGone(person.session, key)
			if code, body := org.leave(person.session, person); code != http.StatusNotFound {
				t.Errorf("leaving twice: %d %s, want 404", code, body)
			}
		})
	}
}

// holder is a person of any of the roles, custom included.
func (o leaveOrg) holder(name, role string) *pgPerson {
	o.t.Helper()
	if role == "custom" {
		return o.custom(name)
	}
	return o.member(name, role)
}

// assertGone reads the organization with each credential: it is as if it did not exist.
func (o leaveOrg) assertGone(tokens ...string) {
	o.t.Helper()
	for _, token := range tokens {
		for _, path := range []string{"", "/members/", "/my-access", "/invites"} {
			if code, body := o.call(token, http.MethodGet, "/api/orgs/"+o.id+path, ""); code != http.StatusNotFound {
				o.t.Errorf("GET %q after leaving: %d %s, want 404", path, code, body)
			}
		}
	}
}

func TestTheAccountableOwnerIsToldToHandTheOrganizationOverBeforeLeaving(t *testing.T) {
	org := newLeaveOrg(t)
	alone := func(when string) {
		code, body := org.leave(org.owner.session, org.owner)
		if code != http.StatusConflict || !strings.Contains(body, handOverFirst) {
			t.Errorf("%s: %d %s, want 409 naming the handover", when, code, body)
		}
		if !org.holdsSomething(org.owner) {
			t.Fatalf("%s: the accountable owner is gone", when)
		}
	}
	alone("the last owner")
	org.member("second", "owner")
	alone("one of two owners")
}

// Nobody makes somebody else leave, and a narrowed key does not leave for its maker.
func TestOnlyThePersonThemselvesLeaves(t *testing.T) {
	org := newLeaveOrg(t)
	target := org.member("target", "developer")
	viewer := org.member("viewer", "viewer")
	developer := org.member("developer", "developer")
	stranger := org.signUp("stranger")
	other := org.signUp("elsewhere")
	org.createOrg(other, "elsewhere")

	for name, attempt := range map[string]struct {
		token string
		want  int
	}{
		"anonymous":                      {"", http.StatusUnauthorized},
		"a stranger":                     {stranger.session, http.StatusNotFound},
		"an owner of another org":        {other.session, http.StatusNotFound},
		"a viewer":                       {viewer.session, http.StatusForbidden},
		"a developer":                    {developer.session, http.StatusForbidden},
		"the target's read-only key":     {org.token(target, map[string]any{"scopes": []string{"read"}}), http.StatusForbidden},
		"the target's key with a policy": {org.token(target, map[string]any{"policyId": org.policy("narrow", "allow", "org:Get")}), http.StatusForbidden},
	} {
		if code, body := org.leave(attempt.token, target); code != attempt.want {
			t.Errorf("%s: %d %s, want %d", name, code, body, attempt.want)
		}
		if !org.holdsSomething(target) {
			t.Fatalf("%s removed the target", name)
		}
	}
	if code, body := org.leave(stranger.session, stranger); code != http.StatusNotFound {
		t.Errorf("a stranger leaving: %d %s, want 404", code, body)
	}
}

// policy stores one custom policy of the org and answers its id.
func (o leaveOrg) policy(name, effect, action string) string {
	o.t.Helper()
	policy, err := o.store.CreatePolicy(credgen.Unchecked(context.Background()), storage.PolicyDraft{OrgID: o.id, Name: name, CreatedBy: o.owner.id,
		Document: []byte(`{"version":1,"statements":[{"effect":"` + effect + `","actions":["` + action + `"],"resources":["*"]}]}`)})
	if err != nil {
		o.t.Fatal(err)
	}
	return policy.ID
}

// A deny on a person is an Owner's to take away, also when the person would take it with them.
func TestAPersonUnderADenyCannotShedItByLeaving(t *testing.T) {
	org := newLeaveOrg(t)
	person := org.member("limited", "developer")
	org.setup(org.owner.session, http.MethodPost, "/api/orgs/"+org.id+"/iam/members/"+person.id+"/policies/",
		jsonOf(map[string]string{"policy": org.policy("no-delete", "deny", "project:Delete"), "scope": "*"}), http.StatusNoContent)
	code, body := org.leave(person.session, person)
	if code != http.StatusForbidden || !strings.Contains(body, "ask an owner") || !org.holdsSomething(person) {
		t.Errorf("leave under a deny: %d %s", code, body)
	}
}

// What an admin who goes made: an invite they sent and a key of a service account.
type madeByAdmin struct{ invite, accountKey string }

// A service account may not read an org: a key that works is refused for that, and a revoked one is unknown.
const keyWorks, keyRevoked = http.StatusForbidden, http.StatusUnauthorized

func (o leaveOrg) adminWithWork(name string) (*pgPerson, *pgPerson, madeByAdmin) {
	o.t.Helper()
	admin := o.member(name, "admin")
	invitee := o.signUp(name + "-invitee")
	invited := o.setup(admin.session, http.MethodPost, "/api/orgs/"+o.id+"/members/",
		jsonOf(map[string]string{"email": invitee.email, "role": "viewer"}), http.StatusCreated)
	link, err := url.Parse(asString(invited["inviteLink"]))
	if err != nil {
		o.t.Fatal(err)
	}
	accounts := "/api/orgs/" + o.id + "/iam/service-accounts/"
	account := asString(o.setup(admin.session, http.MethodPost, accounts, jsonOf(map[string]string{"name": name + "-sa"}), http.StatusCreated)["id"])
	o.setup(admin.session, http.MethodPost, accounts+account+"/policies/", jsonOf(map[string]string{"policy": "ViewerAccess", "scope": "*"}), http.StatusNoContent)
	key := o.setup(admin.session, http.MethodPost, accounts+account+"/keys/", jsonOf(map[string]any{"name": "k", "expiresInDays": 30}), http.StatusCreated)
	return admin, invitee, madeByAdmin{invite: link.Query().Get("invite"), accountKey: asString(key["secret"])}
}

func (o leaveOrg) stillWorks(invitee *pgPerson, work madeByAdmin) []int {
	o.t.Helper()
	accept, _ := o.call(invitee.session, http.MethodPost, "/api/orgs/invites/accept", jsonOf(map[string]string{"token": work.invite}))
	read, _ := o.call(work.accountKey, http.MethodGet, "/api/orgs/"+o.id, "")
	return []int{accept, read}
}

func TestLeavingEndsWhatBeingRemovedEnds(t *testing.T) {
	org := newLeaveOrg(t)
	removed, removedInvitee, removedWork := org.adminWithWork("removed")
	leaver, leaverInvitee, leaverWork := org.adminWithWork("leaver")
	if code, body := org.call(leaverWork.accountKey, http.MethodGet, "/api/orgs/"+org.id, ""); code != keyWorks {
		t.Fatalf("the account key does not work before: %d %s", code, body)
	}
	org.remove(org.id, org.owner, removed)
	if code, body := org.leave(leaver.session, leaver); code != http.StatusOK {
		t.Fatalf("leave: %d %s", code, body)
	}
	want, got := org.stillWorks(removedInvitee, removedWork), org.stillWorks(leaverInvitee, leaverWork)
	if !slices.Equal(got, want) || got[0] < 400 || got[1] != keyRevoked {
		t.Errorf("invite and account key answer %v after leaving, %v after removal", got, want)
	}
}

// together sends the same kind of request for each person at once.
func (o leaveOrg) together(people ...*pgPerson) []int {
	o.t.Helper()
	codes := make([]int, len(people))
	start := make(chan struct{})
	var wait sync.WaitGroup
	for i, person := range people {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			codes[i], _ = o.leave(person.session, person)
		}()
	}
	close(start)
	wait.Wait()
	slices.Sort(codes)
	return codes
}

func TestOwnersLeavingAtTheSameMomentNeverLeaveAnOrganizationWithoutOne(t *testing.T) {
	org := newLeaveOrg(t)
	for _, name := range []string{"a", "b", "c"} {
		first := org.member(name+"-first", "owner")
		if codes := org.together(first, org.owner); !slices.Equal(codes, []int{http.StatusOK, http.StatusConflict}) {
			t.Errorf("an owner and the accountable owner at once: %v", codes)
		}
		second, third := org.member(name+"-second", "owner"), org.member(name+"-third", "owner")
		if codes := org.together(second, third); !slices.Equal(codes, []int{http.StatusOK, http.StatusOK}) {
			t.Errorf("two owners at once: %v", codes)
		}
		twice := org.member(name+"-twice", "owner")
		if codes := org.together(twice, twice); !slices.Equal(codes, []int{http.StatusOK, http.StatusNotFound}) {
			t.Errorf("one owner twice at once: %v", codes)
		}
	}
	var owners int
	if err := org.store.DB().QueryRow(`SELECT count(*) FROM org_members WHERE org_id = $1 AND role = 'owner'`, org.id).Scan(&owners); err != nil || owners != 1 {
		t.Errorf("owners left = %d (%v), want the accountable one", owners, err)
	}
}

// A database that fails at the commit (a full disk) leaves the person, their invite and their keys as they were.
func TestALeaveThatFailsAtTheCommitChangesNothing(t *testing.T) {
	org := newLeaveOrg(t)
	leaver, invitee, work := org.adminWithWork("leaver")
	if _, err := org.store.DB().Exec(`
		CREATE FUNCTION refuse_leave() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'disk full'; END $$;
		CREATE CONSTRAINT TRIGGER refuse_leave AFTER DELETE ON org_members DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW EXECUTE FUNCTION refuse_leave()`); err != nil {
		t.Fatal(err)
	}
	code, body := org.leave(leaver.session, leaver)
	if code != http.StatusInternalServerError || strings.Contains(body, "disk full") {
		t.Errorf("leave: %d %s, want a plain 500", code, body)
	}
	if got := org.stillWorks(invitee, work); got[0] != http.StatusOK || got[1] != keyWorks || !org.holdsSomething(leaver) {
		t.Errorf("after a failed leave: invite and key %v, member %v", got, org.holdsSomething(leaver))
	}
}

// A leave that waits on the database ends with the request: nothing is half done.
func TestALeaveThatHangsChangesNothingWhenTheCallerGivesUp(t *testing.T) {
	org := newLeaveOrg(t)
	person := org.member("waiting", "developer")
	held, err := org.store.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback() }()
	if _, err := held.Exec(`SELECT 1 FROM orgs WHERE id = $1 FOR UPDATE`, org.id); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/orgs/"+org.id+"/members/"+person.id, nil)
	request.Header.Set("Authorization", "Bearer "+person.session)
	recorder := httptest.NewRecorder()
	org.router.ServeHTTP(recorder, request)
	if err := held.Rollback(); err != nil {
		t.Fatal(err)
	}
	if recorder.Code < http.StatusInternalServerError || !org.holdsSomething(person) {
		t.Errorf("leave that waited: %d %s, member %v", recorder.Code, recorder.Body.String(), org.holdsSomething(person))
	}
}

// The other way round: after a handover the former accountable owner leaves and the new one is held.
func TestAfterAHandoverTheFormerOwnerLeavesAndTheNewOneIsHeld(t *testing.T) {
	org := newLeaveOrg(t)
	next := org.member("next", "admin")
	if _, err := org.transfers().TransferOwnership(credgen.Unchecked(context.Background()), org.id, org.owner.id, next.id); err != nil {
		t.Fatal(err)
	}
	if code, body := org.leave(next.session, next); code != http.StatusConflict || !strings.Contains(body, handOverFirst) {
		t.Errorf("the new accountable owner leaving: %d %s", code, body)
	}
	if code, body := org.leave(org.owner.session, org.owner); code != http.StatusOK {
		t.Errorf("the former accountable owner leaving: %d %s", code, body)
	}
}

// Somebody who left and was invited again can leave again.
func TestAPersonWhoCameBackCanLeaveAgain(t *testing.T) {
	org := newLeaveOrg(t)
	person := org.member("again", "developer")
	for round := 1; round <= 2; round++ {
		if code, body := org.leave(person.session, person); code != http.StatusOK || org.holdsSomething(person) {
			t.Fatalf("round %d: %d %s", round, code, body)
		}
		if round == 1 {
			org.join(org.id, org.owner, person, "viewer")
		}
	}
}

func TestAHandoverToSomebodyWhoIsLeavingNeverLeavesTheOrganizationWithoutItsOwner(t *testing.T) {
	org := newLeaveOrg(t)
	transfers := org.transfers()
	owner := org.owner
	for round := range 6 {
		next := org.member("next"+strconv.Itoa(round), "admin")
		done := make(chan error, 1)
		go func() {
			_, err := transfers.TransferOwnership(credgen.Unchecked(context.Background()), org.id, owner.id, next.id)
			done <- err
		}()
		code, body := org.leave(next.session, next)
		transferred := <-done == nil
		if transferred == (code == http.StatusOK) {
			t.Fatalf("round %d: handed over %v and left %d %s", round, transferred, code, body)
		}
		if transferred {
			owner = next
		}
		var held int
		err := org.store.DB().QueryRow(`SELECT count(*) FROM orgs o JOIN org_members m ON m.org_id = o.id AND m.user_id = o.owner_id
			WHERE o.id = $1 AND m.role = 'owner'`, org.id).Scan(&held)
		if err != nil || held != 1 {
			t.Fatalf("round %d: the organization has no accountable owner among its members (%v)", round, err)
		}
	}
}

func TestLeavingWithTheDatabaseDownIsAServerError(t *testing.T) {
	org := newLeaveOrg(t)
	person := org.member("offline", "developer")
	if err := org.store.DB().Close(); err != nil {
		t.Fatal(err)
	}
	if code, body := org.leave(person.session, person); code < http.StatusInternalServerError {
		t.Errorf("leave with the database down: %d %s", code, body)
	}
}

// transfers is the handover as the server wires it.
func (o leaveOrg) transfers() *accountdelete.PostgresStore {
	store := accountdelete.NewPostgresStore(o.store.DB())
	store.SetOwnerGrant(postgres.GrantOrgOwnerInTx)
	return store
}

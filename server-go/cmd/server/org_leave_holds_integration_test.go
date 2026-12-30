//go:build integration

package main

// What leaving must not open or break (EXC-1374): other spellings of the call, other changes at the same
// moment, other orders, and who may not be removed or may not go.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
)

// Only an Owner removes somebody who holds owner access through a policy.
func TestAnAdminCannotRemoveSomebodyWhoIsOwnerByPolicy(t *testing.T) {
	org := newLeaveOrg(t)
	admin := org.member("admin", "admin")
	person := org.custom("by-policy")
	if code, body := org.leave(admin.session, person); code != http.StatusForbidden || !org.holdsSomething(person) {
		t.Errorf("an admin removing an owner by policy: %d %s", code, body)
	}
	if code, body := org.leave(org.owner.session, person); code != http.StatusOK {
		t.Errorf("an owner removing them: %d %s", code, body)
	}
}

// send puts the target on the wire as written: no dot segment, slash or escape is cleaned on the way.
func (o leaveOrg) send(token, method, target, body string, header ...string) (int, string) {
	o.t.Helper()
	req := httptest.NewRequest(method, "http://example.com"+target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	for _, name := range header {
		req.Header.Set(name, http.MethodDelete)
	}
	rec := httptest.NewRecorder()
	o.router.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

type attempt struct{ method, target, body string }

// otherSpellings are calls near the one that leaves, none of which may remove anybody.
func otherSpellings(org, other, me, victim string) []attempt {
	base := "/api/orgs/" + org + "/members/"
	hexed := fmt.Sprintf("%%%02x", me[0]) + me[1:]
	out := []attempt{
		{"PATCH", base + me, `{"role":"owner"}`}, {"PATCH", base + me, `{"role":"admin"}`},
		{"PUT", base + me, "{}"}, {"POST", base + me, "{}"}, {"delete", base + me, ""},
		{"DELETE", base + victim, `{"userId":"` + me + `"}`}, {"DELETE", base + victim + "?userId=" + me, ""},
		{"DELETE", "//api/orgs/" + org + "/members/" + me, ""},
		{"DELETE", "/api/orgs/" + other + "/members/" + me, ""}, {"DELETE", "/api/orgs/" + me + "/members/" + me, ""},
		{"DELETE", "/api/orgs/" + org + "/iam/members/" + me + "/policies/ViewerAccess?scope=*", ""},
		{"DELETE", "/api/orgs/" + org, ""},
	}
	for _, tail := range []string{
		strings.ToUpper(me), hexed, me + "/", "/" + me, "./" + me, victim + "/../" + me, me + "/../" + victim,
		me + "%2F..%2F" + victim, victim + "%2f" + me, me + "%00", me + "%20", me + ";x=" + victim, me + "," + victim,
	} {
		out = append(out, attempt{"DELETE", base + tail, ""})
	}
	return out
}

func TestOnlyTheExactCallLeavesAndItRemovesOnlyTheCaller(t *testing.T) {
	org := newLeaveOrg(t)
	victim := org.member("victim", "developer")
	me := org.member("me", "viewer")
	other := org.createOrg(org.signUp("elsewhere"), "elsewhere")
	stillBoth := func(what string) {
		t.Helper()
		if !org.holdsSomething(victim) || !org.holdsSomething(me) {
			t.Fatalf("%s removed somebody", what)
		}
	}
	for _, a := range otherSpellings(org.id, other, me.id, victim.id) {
		if code, body := org.send(me.session, a.method, a.target, a.body); code < http.StatusBadRequest {
			t.Errorf("%s %s: %d %s", a.method, a.target, code, body)
		}
		stillBoth(a.method + " " + a.target)
	}
	own := "/api/orgs/" + org.id + "/members/" + me.id
	for _, header := range []string{"X-HTTP-Method-Override", "X-Original-URL", "X-Rewrite-URL"} {
		org.send(me.session, http.MethodGet, own, "", header)
		stillBoth(header)
	}
	code, body := org.send(me.session, http.MethodDelete, own+"?userId="+victim.id, `{"userId":"`+victim.id+`"}`)
	if code != http.StatusOK || org.holdsSomething(me) || !org.holdsSomething(victim) {
		t.Errorf("the own path naming somebody else beside it: %d %s", code, body)
	}
}

func (o leaveOrg) assertAccountableOwnerIsAMember(when string) {
	o.t.Helper()
	var held int
	err := o.store.DB().QueryRow(`SELECT count(*) FROM orgs o JOIN org_members m ON m.org_id = o.id AND m.user_id = o.owner_id
		WHERE o.id = $1 AND m.role = 'owner'`, o.id).Scan(&held)
	if err != nil || held != 1 {
		o.t.Fatalf("%s: the organization has no accountable owner among its members (%v)", when, err)
	}
}

// askDeletion records the person's deletion of their own account.
func (o leaveOrg) askDeletion(person *pgPerson) error {
	now := time.Now()
	_, err := accountdelete.NewPostgresStore(o.store.DB()).RequestDeletion(context.Background(), accountdelete.Request{
		UserID: person.id, RequestedBy: accountdelete.RequestedBySelf, Now: now, DueAt: now.Add(time.Hour), CancelHash: accountdelete.HashToken(person.id)})
	return err
}

// against sends the person's leave and the other change at about the same moment; which starts first moves with the round.
func (o leaveOrg) against(round int, person *pgPerson, other func()) {
	o.t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(time.Duration(round%4) * 4 * time.Millisecond)
		other()
	}()
	time.Sleep(time.Duration(round/4) * 4 * time.Millisecond)
	if code, body := o.leave(person.session, person); code >= http.StatusInternalServerError {
		o.t.Errorf("round %d: leave %d %s", round, code, body)
	}
	<-done
	o.assertAccountableOwnerIsAMember("round " + strconv.Itoa(round))
}

func TestLeavingWhileBeingRemovedLoweredOrDeletedHoldsTogether(t *testing.T) {
	org := newLeaveOrg(t)
	path := "/api/orgs/" + org.id + "/members/"
	for round := range 8 {
		n := strconv.Itoa(round)
		removed := org.member("removed"+n, "owner")
		org.against(round, removed, func() { org.call(org.owner.session, http.MethodDelete, path+removed.id, "") })
		lowered := org.member("lowered"+n, "owner")
		org.against(round, lowered, func() { org.call(org.owner.session, http.MethodPatch, path+lowered.id, `{"role":"viewer"}`) })
		if org.holdsSomething(removed) || org.holdsSomething(lowered) {
			t.Fatalf("round %d: somebody who left still holds something", round)
		}
		deleted := org.member("deleted"+n, "owner")
		org.against(round, deleted, func() {
			if err := org.askDeletion(deleted); err != nil && !org.holdsSomething(deleted) {
				t.Logf("round %d: deletion after the leave: %v", round, err)
			}
		})
		lowering := org.member("lowering"+n, "owner")
		org.against(round, lowering, func() { org.call(lowering.session, http.MethodPatch, path+lowering.id, `{"role":"admin"}`) })
	}
}

func TestTheAccountableOwnerStaysWhileTheyDeleteTheirAccountAndOthersLeave(t *testing.T) {
	world := newLeaveOrg(t)
	for round := range 8 {
		n := strconv.Itoa(round)
		boss := world.signUp("boss" + n)
		org := leaveOrg{pgWorld: world.pgWorld, id: world.createOrg(boss, "solo"+n), owner: boss}
		mate := org.member("mate"+n, "admin")
		done := make(chan struct{}, 2)
		go func() { org.leave(mate.session, mate); done <- struct{}{} }()
		go func() {
			time.Sleep(time.Duration(round) * 3 * time.Millisecond)
			// Refused while the organization has another member, recorded once the mate is gone.
			_ = org.askDeletion(boss)
			done <- struct{}{}
		}()
		time.Sleep(time.Duration(round) * 3 * time.Millisecond)
		// Whatever the answer at such a moment, they do not get out.
		if code, body := org.leave(boss.session, boss); code == http.StatusOK {
			t.Errorf("round %d: the accountable owner leaving: %d %s", round, code, body)
		}
		<-done
		<-done
		org.assertAccountableOwnerIsAMember("round " + n)
	}
}

func (o leaveOrg) assertLeaves(what string, person *pgPerson) {
	o.t.Helper()
	if code, body := o.leave(person.session, person); code != http.StatusOK || o.holdsSomething(person) {
		o.t.Errorf("%s: %d %s", what, code, body)
	}
}

// The inviter goes and the invited person stays; who came later leaves, comes back and leaves again.
func TestLeavingInAnyOrderAndWithoutAPassword(t *testing.T) {
	org := newLeaveOrg(t)
	inviter := org.member("inviter", "admin")
	guest := org.signUp("guest")
	org.join(org.id, inviter, guest, "developer")
	org.assertLeaves("the inviter", inviter)
	if !org.holdsSomething(guest) {
		t.Error("the guest went with the inviter")
	}
	org.assertLeaves("the guest", guest)
	org.join(org.id, org.owner, guest, "admin")
	org.assertLeaves("the guest, back as an admin", guest)

	// Sign-in through GitHub or Google only.
	external := org.member("external", "developer")
	if _, err := org.store.DB().Exec(`UPDATE users SET password_hash = '' WHERE id = $1`, external.id); err != nil {
		t.Fatal(err)
	}
	org.assertLeaves("no password", external)

	two := org.member("two", "viewer")
	own := org.createOrg(two, "own-one")
	org.assertLeaves("one of two organizations", two)
	if _, body := org.call(two.session, http.MethodGet, "/api/orgs/", ""); !strings.Contains(body, own) {
		t.Error("the other organization went too")
	}
	only := org.member("only", "viewer")
	org.assertLeaves("the only organization", only)
	org.createOrg(only, "after-leaving")
}

func TestAProjectStaysWhenItsLastMemberLeaves(t *testing.T) {
	org := newLeaveOrg(t)
	last := org.custom("last")
	var key string
	if err := org.store.DB().QueryRow(`SELECT project_id FROM database_instances WHERE org_id = $1 LIMIT 1`, org.id).Scan(&key); err != nil {
		t.Fatal(err)
	}
	reads := func(person *pgPerson) int {
		code, _ := org.call(person.session, http.MethodGet, "/api/provision/"+key, "")
		return code
	}
	if reads(org.owner) != http.StatusOK || reads(last) != http.StatusOK {
		t.Fatal("control: both read the project before")
	}
	org.assertLeaves("the last member of a project", last)
	if code := reads(org.owner); code != http.StatusOK {
		t.Errorf("the owner reading the project after: %d", code)
	}
	if code := reads(last); code != http.StatusNotFound {
		t.Errorf("the person who left reading it: %d, want 404", code)
	}
}

// The question before Leave says this, so it is held here.
func TestASuspendedOrganizationCannotBeLeft(t *testing.T) {
	org := newLeaveOrg(t)
	person := org.member("inside", "developer")
	if _, err := org.store.DB().Exec(`INSERT INTO abuse_suspensions (user_id, reason, suspended_at) VALUES ($1, 'x', now())`, org.owner.id); err != nil {
		t.Fatal(err)
	}
	code, body := org.leave(person.session, person)
	if code != http.StatusForbidden || !strings.Contains(body, "Contact support") || !org.holdsSomething(person) {
		t.Errorf("leaving a suspended organization: %d %s", code, body)
	}
}

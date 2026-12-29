//go:build integration

package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

func TestOrgMemberRoutesRefuseARoleSeenOnAnOldPage(t *testing.T) {
	r, store, orgID := orgWithTwoOwnersAndAnAdmin(t)
	bob := testOrgsSlash + orgID + testMembersSlash + testBobID
	wantMoved := func(what, method, path, body, actor string) {
		t.Helper()
		w := orgRequest(r, method, path, body, actor)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), storage.ErrRoleMoved.Error()) {
			t.Errorf("%s: %d %s, want 409 with the sentence", what, w.Code, w.Body.String())
		}
		if role := roleOf(t, store, orgID, testBobID); role != "viewer" {
			t.Errorf("%s: bob is now %s", what, role)
		}
	}
	if w := orgRequest(r, "PATCH", bob, `{"role":"viewer","seenRole":"admin"}`, testAliceID); w.Code != http.StatusOK {
		t.Fatalf("lower bob: %d %s", w.Code, w.Body.String())
	}
	// Carol's page still says admin.
	wantMoved("role change", "PATCH", bob, `{"role":"developer","seenRole":"admin"}`, testCarolID)
	wantMoved("unknown seen role", "PATCH", bob, `{"role":"developer","seenRole":"emperor"}`, testCarolID)
	wantMoved("removal", "DELETE", bob+"?seenRole=admin", "", testCarolID)

	if w := orgRequest(r, "PATCH", bob, `{"role":"developer","seenRole":7}`, testAliceID); w.Code != http.StatusBadRequest {
		t.Errorf("a seen role that is no text: %d", w.Code)
	}
	// Without the field, as an older caller sends it.
	if w := orgRequest(r, "PATCH", bob, `{"role":"developer"}`, testCarolID); w.Code != http.StatusOK {
		t.Errorf("older caller: %d %s", w.Code, w.Body.String())
	}
	if w := orgRequest(r, "DELETE", bob+"?seenRole=developer", "", testCarolID); w.Code != http.StatusOK {
		t.Errorf("removal with the current role: %d %s", w.Code, w.Body.String())
	}
	// Removed meanwhile, or never more than invited: there is no member to change.
	for _, call := range []struct{ method, path, body string }{
		{"PATCH", bob, `{"role":"admin","seenRole":"developer"}`},
		{"DELETE", bob + "?seenRole=developer", ""},
	} {
		if w := orgRequest(r, call.method, call.path, call.body, testAliceID); w.Code != http.StatusNotFound {
			t.Errorf("%s after removal: %d %s", call.method, w.Code, w.Body.String())
		}
	}
}

func TestPolicyRoutesRefuseARoleSeenOnAnOldPage(t *testing.T) {
	o := newIAMOrg(t)
	policies := iamMembersDir + testDaveID + "/policies/"
	attach := func(body string) *httptest.ResponseRecorder { return o.call("POST", policies, body, testAliceID) }
	old := attach(`{"policy":"AdminAccess","scope":"*","seenRole":"viewer"}`)
	wantCode(t, "attach from an old list", old, http.StatusConflict)
	if !strings.Contains(old.Body.String(), storage.ErrRoleMoved.Error()) {
		t.Errorf("attach refusal: %s", old.Body.String())
	}
	wantCode(t, "detach from an old list", o.call("DELETE", policies+"DeveloperAccess?scope=*&seenRole=viewer", "", testAliceID), http.StatusConflict)
	wantCode(t, "attach with the seen role", attach(`{"policy":"AdminAccess","scope":"*","seenRole":"developer"}`), http.StatusNoContent)
	wantCode(t, "the same attach again", attach(`{"policy":"AdminAccess","scope":"*","seenRole":"developer"}`), http.StatusConflict)
	wantCode(t, "detach with the seen role", o.call("DELETE", policies+"AdminAccess?scope=*&seenRole=admin", "", testAliceID), http.StatusNoContent)
}

// A right seen role opens nothing: the other refusals stand, and somebody without the right is not told the role.
func TestASeenRoleOpensNothingTheCallerMayNotDo(t *testing.T) {
	o := newIAMOrg(t)
	member := func(id string) string { return "/members/" + id }
	patch := func(id, seen, as string) *httptest.ResponseRecorder {
		return o.call("PATCH", member(id), `{"role":"viewer","seenRole":"`+seen+`"}`, as)
	}
	wantCode(t, "developer with a wrong seen role", patch(testBobID, "viewer", testDaveID), http.StatusForbidden)
	wantCode(t, "developer removes with a wrong seen role", o.call("DELETE", member(testBobID)+"?seenRole=viewer", "", testDaveID), http.StatusForbidden)
	wantCode(t, "somebody outside the organization", patch(testBobID, "admin", testFrankID), http.StatusNotFound)
	wantCode(t, "an invite not accepted", patch(testFrankID, "developer", testAliceID), http.StatusNotFound)
	wantCode(t, "the accountable owner, seen right", patch(testAliceID, "owner", testAliceID), http.StatusConflict)
	wantCode(t, "admin on the owner, seen right", patch(testAliceID, "owner", testBobID), http.StatusConflict)
	wantCode(t, "oneself from an old list", patch(testBobID, "developer", testBobID), http.StatusConflict)
	wantCode(t, "oneself, seen right", patch(testBobID, "admin", testBobID), http.StatusOK)
}

//go:build integration

package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// TestUpdateOrgMemberRole_HappyPath: alice (owner) promotes bob from
// developer to admin. Owner has manage-members perm, so the patch lands.
func TestUpdateOrgMemberRole_HappyPath(t *testing.T) {
	r, _ := setupOrgRouter(t)

	w := orgRequest(r, "POST", testOrgsPath, `{"name":"T","slug":"t-update"}`, testAliceID)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /api/orgs: got %d body=%s", w.Code, w.Body.String())
	}
	var org domain.Org
	json.NewDecoder(w.Body).Decode(&org)

	joinOrg(t, r, org.ID, testBobID, "developer", testAliceID)

	w = orgRequest(r, "PATCH", testOrgsSlash+org.ID+testMembersSlash+testBobID,
		`{"role":"admin"}`, testAliceID)
	if w.Code != http.StatusOK {
		t.Errorf("PATCH role: got %d body=%s", w.Code, w.Body.String())
	}
}

func TestUpdateOrgMemberRole_InvalidRole(t *testing.T) {
	r, _ := setupOrgRouter(t)
	w := orgRequest(r, "POST", testOrgsPath, `{"name":"Team","slug":"team-x"}`, testAliceID)
	var org domain.Org
	json.NewDecoder(w.Body).Decode(&org)
	joinOrg(t, r, org.ID, testBobID, "developer", testAliceID)

	w = orgRequest(r, "PATCH", testOrgsSlash+org.ID+testMembersSlash+testBobID,
		`{"role":"emperor"}`, testAliceID)
	if w.Code != http.StatusBadRequest {
		t.Errorf("invalid role: got %d, want 400", w.Code)
	}
}

func TestUpdateOrgMemberRole_NonAdmin_Forbidden(t *testing.T) {
	r, _ := setupOrgRouter(t)
	w := orgRequest(r, "POST", testOrgsPath, `{"name":"Team","slug":"team-x"}`, testAliceID)
	var org domain.Org
	json.NewDecoder(w.Body).Decode(&org)
	joinOrg(t, r, org.ID, testBobID, "developer", testAliceID)

	// Bob is a developer — no manage-members permission. Should 403.
	w = orgRequest(r, "PATCH", testOrgsSlash+org.ID+testMembersSlash+testBobID,
		`{"role":"admin"}`, testBobID)
	if w.Code != http.StatusForbidden {
		t.Errorf("non-admin patch: got %d, want 403", w.Code)
	}
}

func TestUpdateOrgMemberRole_BadJSON(t *testing.T) {
	r, _ := setupOrgRouter(t)
	w := orgRequest(r, "POST", testOrgsPath, `{"name":"T","slug":"t-bad-json"}`, testAliceID)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /api/orgs: got %d body=%s", w.Code, w.Body.String())
	}
	var org domain.Org
	json.NewDecoder(w.Body).Decode(&org)
	joinOrg(t, r, org.ID, testBobID, "developer", testAliceID)

	w = orgRequest(r, "PATCH", testOrgsSlash+org.ID+testMembersSlash+testBobID,
		`not-json`, testAliceID)
	if w.Code != http.StatusBadRequest {
		t.Errorf("bad json: got %d, want 400", w.Code)
	}
}

func TestRemoveOrgMember_HappyPath(t *testing.T) {
	r, _ := setupOrgRouter(t)
	w := orgRequest(r, "POST", testOrgsPath, `{"name":"Team","slug":"team-x"}`, testAliceID)
	var org domain.Org
	json.NewDecoder(w.Body).Decode(&org)
	joinOrg(t, r, org.ID, testBobID, "developer", testAliceID)

	w = orgRequest(r, "DELETE", testOrgsSlash+org.ID+testMembersSlash+testBobID, "", testAliceID)
	if w.Code != http.StatusOK {
		t.Errorf("DELETE member: got %d body=%s", w.Code, w.Body.String())
	}
}

func TestRemoveOrgMember_NonAdminMayOnlyLeave(t *testing.T) {
	r, store := setupOrgRouter(t)
	verifiedAt := time.Now()
	if err := store.CreateUser(t.Context(), &domain.User{ID: testCarolID, Username: testutil.FixtureToken("carol"), Email: "carol@test.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true, EmailVerifiedAt: &verifiedAt}); err != nil {
		t.Fatal(err)
	}
	w := orgRequest(r, "POST", testOrgsPath, `{"name":"Team","slug":"team-x"}`, testAliceID)
	var org domain.Org
	json.NewDecoder(w.Body).Decode(&org)
	joinOrg(t, r, org.ID, testBobID, "developer", testAliceID)
	joinOrg(t, r, org.ID, testCarolID, "viewer", testAliceID)
	members := testOrgsSlash + org.ID + testMembersSlash

	if w = orgRequest(r, "DELETE", members+testCarolID, "", testBobID); w.Code != http.StatusForbidden {
		t.Errorf("removing somebody else: got %d, want 403", w.Code)
	}
	if w = orgRequest(r, "DELETE", members+testBobID, "", testBobID); w.Code != http.StatusOK {
		t.Errorf("leaving: got %d, want 200", w.Code)
	}
}

// The accountable owner is neither removed nor demoted, by another owner or by themselves.
func TestAccountableOwnerMemberChangesAreRefused(t *testing.T) {
	r, store := setupOrgRouter(t)
	w := orgRequest(r, "POST", testOrgsPath, `{"name":"Team","slug":"team-acc"}`, testAliceID)
	var org domain.Org
	json.NewDecoder(w.Body).Decode(&org)
	joinOrg(t, r, org.ID, testBobID, "admin", testAliceID)
	ownerPath := testOrgsSlash + org.ID + testMembersSlash + testAliceID
	bobPolicy := testOrgsSlash + org.ID + testMembersSlash + testBobID

	// Only one owner: the last-owner answer stands.
	if w = orgRequest(r, "DELETE", ownerPath, "", testAliceID); w.Code != http.StatusConflict {
		t.Fatalf("sole owner leaving: got %d body=%s", w.Code, w.Body.String())
	}
	promote := storage.MemberChange{OrgID: org.ID, ActorID: testAliceID, UserID: testBobID}
	if err := store.UpdateOrgMemberRole(credgen.Unchecked(t.Context()), promote, domain.OrgRoleOwner); err != nil {
		t.Fatalf("second owner: %v", err)
	}
	for _, actor := range []string{testAliceID, testBobID} {
		for _, call := range []struct{ method, body string }{{"DELETE", ""}, {"PATCH", `{"role":"viewer"}`}} {
			w = orgRequest(r, call.method, ownerPath, call.body, actor)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), storage.ErrAccountableOwner.Error()) {
				t.Errorf("%s by %s: got %d body=%s", call.method, actor, w.Code, w.Body.String())
			}
		}
	}
	if w = orgRequest(r, "DELETE", bobPolicy, "", testAliceID); w.Code != http.StatusOK {
		t.Errorf("removing the other owner: got %d body=%s", w.Code, w.Body.String())
	}
}

// ListPendingInvites: invite a non-existent user (by email), then list
// pending invites and expect ≥1 entry. Existing invite-by-userId path
// auto-adds the member; the email path queues a PendingInvite row.

func TestListPendingInvites_Empty(t *testing.T) {
	r, _ := setupOrgRouter(t)
	w := orgRequest(r, "POST", testOrgsPath, `{"name":"Team","slug":"team-x"}`, testAliceID)
	var org domain.Org
	json.NewDecoder(w.Body).Decode(&org)

	w = orgRequest(r, "GET", testOrgsSlash+org.ID+"/invites", "", testAliceID)
	if w.Code != http.StatusOK {
		t.Errorf("ListPendingInvites: got %d", w.Code)
	}
	var invites []domain.PendingInvite
	json.NewDecoder(w.Body).Decode(&invites)
	if invites == nil {
		t.Error("invites should be [] not null — handler normalises")
	}
}

func TestListPendingInvites_NonMember_404(t *testing.T) {
	r, _ := setupOrgRouter(t)
	w := orgRequest(r, "POST", testOrgsPath, `{"name":"Team","slug":"team-x"}`, testAliceID)
	var org domain.Org
	json.NewDecoder(w.Body).Decode(&org)

	// Bob is not a member, not platform-admin → 404 (org existence hidden).
	w = orgRequest(r, "GET", testOrgsSlash+org.ID+"/invites", "", testBobID)
	if w.Code != http.StatusNotFound {
		t.Errorf("non-member: got %d, want 404", w.Code)
	}
}

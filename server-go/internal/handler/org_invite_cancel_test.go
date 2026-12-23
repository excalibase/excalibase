//go:build integration

package handler

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// A sent invite can be taken back: its link stops at once, and only an org
// owner or admin of its own org can.
func TestCancelPendingInvite(t *testing.T) {
	r, store := setupOrgRouter(t)
	createOrg := func(slug, owner string) string {
		var org struct{ ID string }
		json.NewDecoder(orgRequest(r, "POST", testOrgsPath, `{"name":"`+slug+`","slug":"`+slug+`"}`, owner).Body).Decode(&org)
		return org.ID
	}
	orgID, otherOrg := createOrg("cancel-org", testAliceID), createOrg("other-org", testBobID)
	var sent struct{ InviteLink string }
	json.NewDecoder(orgRequest(r, "POST", testOrgsSlash+orgID+testMembersPath, `{"email":"bob@test.com","role":"developer"}`, testAliceID).Body).Decode(&sent)
	_, token, found := strings.Cut(sent.InviteLink, "invite=")
	if !found {
		t.Fatalf("no invite link: %+v", sent)
	}
	listed, err := store.ListPendingInvites(t.Context(), orgID)
	if err != nil || len(listed) != 1 {
		t.Fatalf("pending invites: %v %v", listed, err)
	}
	path := func(org string, id int64) string {
		return testOrgsSlash + org + "/invites/" + strconv.FormatInt(id, 10)
	}
	madeUp := orgRequest(r, "DELETE", path(orgID, listed[0].ID+1000), "", testAliceID)
	if madeUp.Code != http.StatusNotFound {
		t.Fatalf("made-up id: %d %s", madeUp.Code, madeUp.Body.String())
	}
	refused := func(who, org, userID string, want int) {
		t.Helper()
		if w := orgRequest(r, "DELETE", path(org, listed[0].ID), "", userID); w.Code != want {
			t.Errorf("%s: got %d %s, want %d", who, w.Code, w.Body.String(), want)
		}
	}
	refused("someone outside the org", orgID, testBobID, http.StatusNotFound)
	if w := orgRequest(r, "DELETE", path(otherOrg, listed[0].ID), "", testBobID); w.Code != http.StatusNotFound || w.Body.String() != madeUp.Body.String() {
		t.Errorf("another org's invite id answers %d %s, want the answer of a made-up id", w.Code, w.Body.String())
	}
	verified := time.Now()
	if err := store.CreateUser(t.Context(), &domain.User{ID: "u-viewer", Username: "vera", Email: "vera@test.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true, EmailVerifiedAt: &verified}); err != nil {
		t.Fatal(err)
	}
	joinOrg(t, r, orgID, "u-viewer", "viewer", testAliceID)
	refused("a viewer", orgID, "u-viewer", http.StatusForbidden)

	if w := orgRequest(r, "DELETE", path(orgID, listed[0].ID), "", testAliceID); w.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", w.Code, w.Body.String())
	}
	if w := orgRequest(r, "POST", testOrgsPath+"/invites/accept", `{"token":"`+token+`"}`, testBobID); w.Code == http.StatusOK {
		t.Errorf("a cancelled link still joins: %s", w.Body.String())
	}
	if left, _ := store.ListPendingInvites(t.Context(), orgID); len(left) != 0 {
		t.Errorf("still listed: %v", left)
	}
	assertInviteCancelAudited(t, store, orgID)
}

func assertInviteCancelAudited(t *testing.T, store *pgstore.Store, orgID string) {
	t.Helper()
	entries, err := store.QueryAudit(t.Context(), 20)
	if err != nil {
		t.Fatal(err)
	}
	audited := false
	for _, entry := range entries {
		audited = audited || (entry.Action == "org.invite_cancel" && entry.UserID == testAliceID && entry.ResourceID == orgID)
	}
	if !audited {
		t.Errorf("no audit row for the cancel: %+v", entries)
	}
}

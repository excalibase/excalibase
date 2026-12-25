//go:build integration

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/go-chi/chi/v5"
)

var testCarolID = testutil.FixtureToken("carol-id")

// orgWithTwoOwnersAndAnAdmin: alice and carol own the org, bob administers it.
func orgWithTwoOwnersAndAnAdmin(t *testing.T) (chi.Router, *pgstore.Store, string) {
	t.Helper()
	r, store := setupOrgRouter(t)
	w := orgRequest(r, "POST", testOrgsPath, `{"name":"Owners","slug":"owners"}`, testAliceID)
	if w.Code != http.StatusCreated {
		t.Fatalf("create org: %d %s", w.Code, w.Body.String())
	}
	var org domain.Org
	if err := json.NewDecoder(w.Body).Decode(&org); err != nil {
		t.Fatal(err)
	}
	joinOrg(t, r, org.ID, testBobID, domain.OrgRoleAdmin, testAliceID)
	verifiedAt := time.Now()
	if err := store.CreateUser(t.Context(), &domain.User{
		ID: testCarolID, Username: testutil.FixtureToken("carol"), Email: "carol@test.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true, EmailVerifiedAt: &verifiedAt,
	}); err != nil {
		t.Fatalf("create carol: %v", err)
	}
	second := &domain.OrgMember{OrgID: org.ID, UserID: testCarolID, Role: domain.OrgRoleOwner, AddedBy: testAliceID}
	if err := store.AddOrgMember(storeCtx(t), second); err != nil {
		t.Fatalf("second owner: %v", err)
	}
	return r, store, org.ID
}

func roleOf(t *testing.T, store *pgstore.Store, orgID, userID string) string {
	t.Helper()
	member, err := store.GetOrgMember(t.Context(), orgID, userID)
	if err != nil || member == nil {
		t.Fatalf("member %s: %+v %v", userID, member, err)
	}
	return member.Role
}

// EXC-444: an admin holds manage_members, which must not reach an owner.
func TestOrgMember_AdminCannotDemoteOrRemoveAnOwner(t *testing.T) {
	r, store, orgID := orgWithTwoOwnersAndAnAdmin(t)
	// Alice is the accountable owner, refused as such before anyone's rank is asked.
	for owner, want := range map[string]int{testAliceID: http.StatusConflict, testCarolID: http.StatusForbidden} {
		path := testOrgsSlash + orgID + testMembersSlash + owner
		if w := orgRequest(r, "PATCH", path, `{"role":"viewer"}`, testBobID); w.Code != want {
			t.Errorf("admin demotes owner %s: got %d %s, want %d", owner, w.Code, w.Body.String(), want)
		}
		if w := orgRequest(r, "DELETE", path, "", testBobID); w.Code != want {
			t.Errorf("admin removes owner %s: got %d %s, want %d", owner, w.Code, w.Body.String(), want)
		}
		if role := roleOf(t, store, orgID, owner); role != domain.OrgRoleOwner {
			t.Errorf("owner %s is now %q", owner, role)
		}
	}
}

func TestOrgMember_OwnerDemotesAndRemovesAnotherOwner(t *testing.T) {
	r, store, orgID := orgWithTwoOwnersAndAnAdmin(t)
	path := testOrgsSlash + orgID + testMembersSlash + testCarolID
	if w := orgRequest(r, "PATCH", path, `{"role":"admin"}`, testAliceID); w.Code != http.StatusOK {
		t.Fatalf("owner demotes owner: got %d %s", w.Code, w.Body.String())
	}
	if role := roleOf(t, store, orgID, testCarolID); role != domain.OrgRoleAdmin {
		t.Fatalf("carol is %q, want admin", role)
	}
	if w := orgRequest(r, "DELETE", path, "", testBobID); w.Code != http.StatusOK {
		t.Fatalf("admin removes a former owner: got %d %s", w.Code, w.Body.String())
	}
}

// The last-owner answer comes first, whoever asks.
func TestOrgMember_AdminActingOnTheSoleOwnerGets409(t *testing.T) {
	r, store, orgID := orgWithTwoOwnersAndAnAdmin(t)
	carol := testOrgsSlash + orgID + testMembersSlash + testCarolID
	if w := orgRequest(r, "DELETE", carol, "", testAliceID); w.Code != http.StatusOK {
		t.Fatalf("owner removes the other owner: got %d %s", w.Code, w.Body.String())
	}
	alice := testOrgsSlash + orgID + testMembersSlash + testAliceID
	if w := orgRequest(r, "PATCH", alice, `{"role":"viewer"}`, testBobID); w.Code != http.StatusConflict {
		t.Errorf("admin demotes the sole owner: got %d %s, want 409", w.Code, w.Body.String())
	}
	if w := orgRequest(r, "DELETE", alice, "", testBobID); w.Code != http.StatusConflict {
		t.Errorf("admin removes the sole owner: got %d %s, want 409", w.Code, w.Body.String())
	}
	if role := roleOf(t, store, orgID, testAliceID); role != domain.OrgRoleOwner {
		t.Errorf("alice is now %q", role)
	}
}

func TestOrgMember_OwnerDemotesThemselfWhileAnotherOwnerStays(t *testing.T) {
	r, store, orgID := orgWithTwoOwnersAndAnAdmin(t)
	carol := testOrgsSlash + orgID + testMembersSlash + testCarolID
	if w := orgRequest(r, "PATCH", carol, `{"role":"developer"}`, testCarolID); w.Code != http.StatusOK {
		t.Fatalf("owner demotes themself: got %d %s", w.Code, w.Body.String())
	}
	if role := roleOf(t, store, orgID, testCarolID); role != domain.OrgRoleDeveloper {
		t.Fatalf("carol is %q, want developer", role)
	}
}

func TestOrgMember_OwnerLeavesWhileAnotherOwnerStays(t *testing.T) {
	r, store, orgID := orgWithTwoOwnersAndAnAdmin(t)
	carol := testOrgsSlash + orgID + testMembersSlash + testCarolID
	if w := orgRequest(r, "DELETE", carol, "", testCarolID); w.Code != http.StatusOK {
		t.Fatalf("owner leaves: got %d %s", w.Code, w.Body.String())
	}
	if member, _ := store.GetOrgMember(t.Context(), orgID, testCarolID); member != nil {
		t.Fatalf("carol is still a member: %+v", member)
	}
}

func TestOrgMember_AdminRemovesThemself(t *testing.T) {
	r, store, orgID := orgWithTwoOwnersAndAnAdmin(t)
	bob := testOrgsSlash + orgID + testMembersSlash + testBobID
	if w := orgRequest(r, "DELETE", bob, "", testBobID); w.Code != http.StatusOK {
		t.Fatalf("admin leaves: got %d %s", w.Code, w.Body.String())
	}
	if member, _ := store.GetOrgMember(t.Context(), orgID, testBobID); member != nil {
		t.Fatalf("bob is still a member: %+v", member)
	}
}

// storeCtx is a context for setting up rows straight through the store, outside any request.
func storeCtx(t *testing.T) context.Context { return credgen.Unchecked(t.Context()) }

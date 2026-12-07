//go:build integration

package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A member below admin belongs to the org and still manages no members.
func TestOrgMember_ADeveloperCannotInviteChangeOrRemoveMembers(t *testing.T) {
	r, store := setupOrgRouter(t)
	created := orgRequest(r, "POST", testOrgsPath, `{"name":"DevOrg","slug":"dev-org"}`, testAliceID)
	var org domain.Org
	if err := json.NewDecoder(created.Body).Decode(&org); err != nil {
		t.Fatal(err)
	}
	members := testOrgsSlash + org.ID + testMembersPath
	invited := orgRequest(r, "POST", members, `{"userId":"`+testBobID+`","role":"developer"}`, testAliceID)
	if invited.Code != http.StatusCreated {
		t.Fatalf("invite bob: got %d %s", invited.Code, invited.Body.String())
	}
	acceptInvite(t, r, invited, testBobID)

	alice := testOrgsSlash + org.ID + testMembersSlash + testAliceID
	attempts := []struct{ name, method, path, body string }{
		{"invite", "POST", members, `{"email":"carol@example.com","role":"viewer"}`},
		{"change a role", "PATCH", alice, `{"role":"viewer"}`},
		{"remove a member", "DELETE", alice, ""},
	}
	for _, attempt := range attempts {
		if w := orgRequest(r, attempt.method, attempt.path, attempt.body, testBobID); w.Code != http.StatusForbidden {
			t.Errorf("developer may not %s: got %d %s, want 403", attempt.name, w.Code, w.Body.String())
		}
	}
	owner, err := store.GetOrgMember(t.Context(), org.ID, testAliceID)
	if err != nil || owner == nil || owner.Role != domain.OrgRoleOwner {
		t.Fatalf("alice after the refused calls: %+v %v", owner, err)
	}
}

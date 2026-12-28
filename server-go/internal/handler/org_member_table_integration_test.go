//go:build integration

package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

type memberTable struct {
	Actors    []string            `json:"actors"`
	Targets   []string            `json:"targets"`
	MayChange map[string][]string `json:"mayChange"`
	Custom    struct {
		ServerRemoves []string `json:"serverRemoves"`
	} `json:"custom"`
}

// The table Studio's Users page is tested against, so the screen and the server cannot differ.
func TestOrgMemberChangesFollowTheSharedTable(t *testing.T) {
	raw, err := os.ReadFile("../../../shared-fixtures/org-member-changes.json")
	if err != nil {
		t.Fatal(err)
	}
	var table memberTable
	if err := json.Unmarshal(raw, &table); err != nil || len(table.Actors) != 5 || len(table.Targets) != 5 {
		t.Fatalf("table: %v, %d actors, %d targets", err, len(table.Actors), len(table.Targets))
	}
	r, store := setupOrgRouter(t)
	cell := 0
	for _, actor := range table.Actors {
		for _, target := range table.Targets {
			if actor == "accountable" && target == "accountable" {
				continue
			}
			cell += 2
			assertMemberCalls(t, r, store, memberPair{n: cell, actor: actor, target: target, want: slices.Contains(table.MayChange[actor], target)})
			assertMyAccess(t, r, seedMemberCell(t, store, cell+10000, actor, target), len(table.MayChange[actor]) > 0)
		}
	}
	for i, actor := range table.Actors {
		assertCustomRemoval(t, r, store, memberPair{n: 20000 + i, actor: actor, want: slices.Contains(table.Custom.ServerRemoves, actor)})
	}
}

// assertCustomRemoval removes a person who has no org-wide role and holds owner access on one project.
func assertCustomRemoval(t *testing.T, r chi.Router, store *postgres.Store, pair memberPair) {
	t.Helper()
	cell := seedMemberCell(t, store, pair.n, pair.actor, domain.OrgRoleViewer)
	change := func(policy, scope string) storage.AttachmentChange {
		return storage.AttachmentChange{MemberChange: storage.MemberChange{OrgID: cell.id, ActorID: testAliceID, UserID: cell.target},
			Policy: storage.PolicyRef{Managed: policy}, Scope: scope}
	}
	if err := store.AttachPolicy(credgen.Unchecked(t.Context()), change("OwnerAccess", "project/prj-abcdefghij")); err != nil {
		t.Fatal(err)
	}
	if err := store.DetachPolicy(credgen.Unchecked(t.Context()), change("ViewerAccess", "*")); err != nil {
		t.Fatal(err)
	}
	w := orgRequest(r, "DELETE", testOrgsSlash+cell.id+testMembersSlash+cell.target, "", cell.actor)
	if got := w.Code == http.StatusOK; got != pair.want {
		t.Errorf("remove a custom person by %s: got %d %s, want allowed=%v", pair.actor, w.Code, w.Body.String(), pair.want)
	}
}

type memberPair struct {
	n             int
	actor, target string
	want          bool
}

// assertMemberCalls asks for a role change and a removal, each in an org of its own.
func assertMemberCalls(t *testing.T, r chi.Router, store *postgres.Store, pair memberPair) {
	t.Helper()
	for i, call := range []struct{ method, body string }{{"PATCH", `{"role":"developer"}`}, {"DELETE", ""}} {
		org := seedMemberCell(t, store, pair.n-i, pair.actor, pair.target)
		w := orgRequest(r, call.method, testOrgsSlash+org.id+testMembersSlash+org.target, call.body, org.actor)
		if got := w.Code == http.StatusOK; got != pair.want {
			t.Errorf("%s %s by %s: got %d %s, want allowed=%v", call.method, pair.target, pair.actor, w.Code, w.Body.String(), pair.want)
		}
	}
}

type memberCell struct{ id, actor, target string }

// seedMemberCell makes an org with its accountable owner, the actor and the target.
func seedMemberCell(t *testing.T, store *postgres.Store, n int, actor, target string) memberCell {
	t.Helper()
	cell := memberCell{id: fmt.Sprintf("org-%d", n), actor: testAliceID, target: testAliceID}
	org := &domain.Org{ID: cell.id, Name: cell.id, Slug: cell.id, Tier: domain.Free, OwnerID: testAliceID}
	if err := store.CreateOrg(t.Context(), org); err != nil {
		t.Fatal(err)
	}
	add := func(userID, role string) {
		member := &domain.OrgMember{OrgID: cell.id, UserID: userID, Role: role, AddedBy: testAliceID}
		if err := store.AddOrgMember(credgen.Unchecked(t.Context()), member); err != nil {
			t.Fatalf("add %s: %v", role, err)
		}
	}
	add(testAliceID, domain.OrgRoleOwner)
	person := func(kind, role string) string {
		if role == "accountable" {
			return testAliceID
		}
		id := fmt.Sprintf("%s-%d", kind, n)
		user := &domain.User{ID: id, Username: testutil.FixtureToken(id), Email: id + "@test.com",
			PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
		if err := store.CreateUser(t.Context(), user); err != nil {
			t.Fatal(err)
		}
		add(id, role)
		return id
	}
	cell.actor, cell.target = person("actor", actor), person("target", target)
	return cell
}

func assertMyAccess(t *testing.T, r chi.Router, cell memberCell, want bool) {
	t.Helper()
	w := orgRequest(r, "GET", testOrgsSlash+cell.id+"/my-access", "", cell.actor)
	var body struct {
		Actions map[authz.Action]bool `json:"actions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("my-access: %d %s", w.Code, w.Body.String())
	}
	for _, action := range []authz.Action{authz.IAMUpdateMember, authz.IAMRemoveMember} {
		if body.Actions[action] != want {
			t.Errorf("my-access %s for %s = %v, want %v", action, cell.actor, body.Actions[action], want)
		}
	}
}

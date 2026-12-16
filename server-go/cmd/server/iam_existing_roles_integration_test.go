//go:build integration

package main

import (
	"context"
	"fmt"
	"net/http"
	"testing"
)

// existingRoleAnswers is what each org role could do on the day IAM was off, for requests whose
// answer is the role ladder alone: read the member list (Viewer and up), invite and change roles
// (Admin and up). A member of an org that predates the policy mirror must get exactly these
// answers the moment the gate is always on, not a refusal until some background job finishes.
var existingRoleAnswers = []struct {
	role                  string
	list, invite, setRole int
}{
	{"viewer", http.StatusOK, http.StatusForbidden, http.StatusForbidden},
	{"developer", http.StatusOK, http.StatusForbidden, http.StatusForbidden},
	{"admin", http.StatusOK, http.StatusCreated, http.StatusOK},
	{"owner", http.StatusOK, http.StatusCreated, http.StatusOK},
}

// preMirrorWorld makes an org with one member per role, then empties the policy mirror as it is on a
// database whose member rows predate migration 177. The returned people are keyed by role.
func preMirrorWorld(t *testing.T) (*pgWorld, string, map[string]*pgPerson, *pgPerson) {
	t.Helper()
	world := newPGWorld(t)
	boss := world.signUp("boss")
	org := world.createOrg(boss, "legacy")
	people := map[string]*pgPerson{}
	for _, row := range existingRoleAnswers {
		people[row.role] = world.signUp("p-" + row.role)
		if row.role != "owner" {
			world.join(org, boss, people[row.role], row.role)
		}
	}
	// "owner" is the org's creator, a second owner is made by promotion.
	world.join(org, boss, people["owner"], "viewer")
	if _, err := world.store.DB().ExecContext(context.Background(), `UPDATE org_members SET role = 'owner' WHERE org_id = $1 AND user_id = $2`, org, people["owner"].id); err != nil {
		t.Fatal(err)
	}
	world.join(org, boss, world.signUp("target"), "viewer")
	if _, err := world.store.DB().ExecContext(context.Background(), `DELETE FROM iam_attachments WHERE source = 'mirror'`); err != nil {
		t.Fatal(err)
	}
	return world, org, people, boss
}

func assertRoleAnswers(t *testing.T, world *pgWorld, org string, people map[string]*pgPerson, target *pgPerson) {
	t.Helper()
	for i, row := range existingRoleAnswers {
		person := people[row.role]
		if got, _ := world.call(person.session, http.MethodGet, "/api/orgs/"+org+"/members/", ""); got != row.list {
			t.Errorf("%s listing members: %d, want %d", row.role, got, row.list)
		}
		invite := jsonOf(map[string]string{"email": fmt.Sprintf("new%d@iam.example.test", i), "role": "viewer"})
		if got, _ := world.call(person.session, http.MethodPost, "/api/orgs/"+org+"/members/", invite); got != row.invite {
			t.Errorf("%s inviting: %d, want %d", row.role, got, row.invite)
		}
		role := jsonOf(map[string]string{"role": "viewer"})
		if got, _ := world.call(person.session, http.MethodPatch, "/api/orgs/"+org+"/members/"+target.id, role); got != row.setRole {
			t.Errorf("%s changing a role: %d, want %d", row.role, got, row.setRole)
		}
	}
}

// TestExistingMembersKeepTheirAccessOnceTheMirrorIsReconciled is the guard against locking people out:
// rows that existed before IAM answer the same under the always-on gate as the role ladder did.
func TestExistingMembersKeepTheirAccessOnceTheMirrorIsReconciled(t *testing.T) {
	world, org, people, _ := preMirrorWorld(t)
	target := world.persons["target"]
	if err := reconcileIAMMirrorBeforeServing(context.Background(), world.store); err != nil {
		t.Fatal(err)
	}
	assertRoleAnswers(t, world, org, people, target)
}

// TestAMemberWithNoMirrorRowIsRefusedUntilReconciled documents why the start waits for the reconcile.
func TestAMemberWithNoMirrorRowIsRefusedUntilReconciled(t *testing.T) {
	world, org, people, _ := preMirrorWorld(t)
	if got, _ := world.call(people["viewer"].session, http.MethodGet, "/api/orgs/"+org+"/members/", ""); got == http.StatusOK {
		t.Fatalf("a member with no mirror row was served (%d): the reconcile would not be needed", got)
	}
	if err := reconcileIAMMirrorBeforeServing(context.Background(), world.store); err != nil {
		t.Fatal(err)
	}
	if got, _ := world.call(people["viewer"].session, http.MethodGet, "/api/orgs/"+org+"/members/", ""); got != http.StatusOK {
		t.Fatalf("after the reconcile the viewer got %d, want 200", got)
	}
}

// TestAStrangerStaysOutAfterTheReconcile: the reconcile adds rows only for members, so a person with no
// membership gets no more than before.
func TestAStrangerStaysOutAfterTheReconcile(t *testing.T) {
	world, org, _, _ := preMirrorWorld(t)
	stranger := world.signUp("stranger")
	if err := reconcileIAMMirrorBeforeServing(context.Background(), world.store); err != nil {
		t.Fatal(err)
	}
	if got, _ := world.call(stranger.session, http.MethodGet, "/api/orgs/"+org+"/members/", ""); got == http.StatusOK {
		t.Fatalf("a stranger listed an org's members (%d)", got)
	}
}

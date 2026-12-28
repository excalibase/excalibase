//go:build integration

package postgres

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func (e *iamEnv) seen(actor, user, role string) storage.MemberChange {
	change := e.change(actor, user)
	change.SeenRole = role
	return change
}

func (e *iamEnv) wantMoved(what string, err error, user, kept string) {
	e.t.Helper()
	if !errors.Is(err, storage.ErrRoleMoved) {
		e.t.Errorf("%s: %v, want ErrRoleMoved", what, err)
	}
	if got := e.rowRole(user); got != kept {
		e.t.Errorf("%s: the role is now %q, want %q", what, got, kept)
	}
}

// Every role up and down, the owner included: a change or removal from an old list changes nothing.
func TestMemberChangeFromAnOldListIsRefused(t *testing.T) {
	env := newIAMEnv(t)
	person := env.member("u-old-list", domain.OrgRoleViewer)
	roles := []string{domain.OrgRoleOwner, domain.OrgRoleAdmin, domain.OrgRoleDeveloper, domain.OrgRoleViewer}
	for _, held := range roles {
		if _, err := env.store.db.Exec(updateRoleSQL, held, writeOrgID, person); err != nil {
			t.Fatal(err)
		}
		for _, seen := range append(roles, "custom", "emperor") {
			if seen == held {
				continue
			}
			err := env.store.UpdateOrgMemberRole(env.ctx(), env.seen(env.owner, person, seen), domain.OrgRoleAdmin)
			env.wantMoved("change "+held+" seen "+seen, err, person, held)
			err = env.store.RemoveOrgMember(env.ctx(), env.seen(env.owner, person, seen))
			env.wantMoved("remove "+held+" seen "+seen, err, person, held)
		}
	}
}

func TestMemberChangeWithTheSeenRoleOrNoneStillWorks(t *testing.T) {
	env := newIAMEnv(t)
	person := env.member("u-current", domain.OrgRoleViewer)
	steps := []struct{ seen, to string }{{"viewer", "admin"}, {"admin", "developer"}, {"", "viewer"}, {"", "admin"}}
	for _, step := range steps {
		if err := env.store.UpdateOrgMemberRole(env.ctx(), env.seen(env.owner, person, step.seen), step.to); err != nil {
			t.Fatalf("seen %q to %s: %v", step.seen, step.to, err)
		}
	}
	// The same request again: the role is not the one seen any more.
	again := env.seen(env.owner, person, "admin")
	if err := env.store.UpdateOrgMemberRole(env.ctx(), again, domain.OrgRoleViewer); err != nil {
		t.Fatal(err)
	}
	env.wantMoved("the same request twice", env.store.UpdateOrgMemberRole(env.ctx(), again, domain.OrgRoleViewer), person, "viewer")
	if err := env.store.RemoveOrgMember(env.ctx(), env.seen(env.owner, person, "viewer")); err != nil {
		t.Fatalf("remove with the current role: %v", err)
	}
	for _, err := range []error{
		env.store.UpdateOrgMemberRole(env.ctx(), env.seen(env.owner, person, "viewer"), domain.OrgRoleAdmin),
		env.store.RemoveOrgMember(env.ctx(), env.seen(env.owner, person, "viewer")),
		env.store.RemovePrincipal(env.ctx(), env.seen(env.owner, person, "viewer")),
	} {
		if !errors.Is(err, storage.ErrOrgMemberNotFound) {
			t.Errorf("removed meanwhile: %v, want member not found", err)
		}
	}
}

// Every kind of change from one list, the same one twice included: one is made and the other refused.
func TestTwoChangesFromOneListAtTheSameMomentOnlyOneWins(t *testing.T) {
	env := newIAMEnv(t)
	person := env.member("u-race", domain.OrgRoleViewer)
	change := func() storage.MemberChange { return env.seen(env.owner, person, "admin") }
	lower := func(to string) func() error {
		return func() error { return env.store.UpdateOrgMemberRole(env.ctx(), change(), to) }
	}
	remove := func() error { return env.store.RemoveOrgMember(env.ctx(), change()) }
	attachViewer := func() error {
		return env.store.AttachPolicy(env.ctx(), storage.AttachmentChange{MemberChange: change(),
			Policy: storage.PolicyRef{Managed: "ViewerAccess"}, Scope: "*"})
	}
	pairs := map[string][2]func() error{
		"two roles":         {lower("viewer"), lower("developer")},
		"the same twice":    {lower("viewer"), lower("viewer")},
		"role and removal":  {lower("viewer"), remove},
		"role and a policy": {lower("developer"), attachViewer},
	}
	for name, pair := range pairs {
		for range raceRounds {
			env.oneOfTwoWins(name, person, pair)
		}
	}
}

// oneOfTwoWins makes the person an Admin, runs both changes at once and wants exactly the second refused.
func (e *iamEnv) oneOfTwoWins(name, person string, pair [2]func() error) {
	e.t.Helper()
	if _, err := e.store.db.Exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'admin')
		ON CONFLICT (org_id, user_id) DO UPDATE SET role = 'admin'`, writeOrgID, person); err != nil {
		e.t.Fatal(err)
	}
	var results [2]error
	var wg sync.WaitGroup
	for i, write := range pair {
		wg.Go(func() { results[i] = write() })
	}
	wg.Wait()
	won := slices.Index(results[:], nil)
	if won < 0 {
		e.t.Fatalf("%s: nobody won: %v", name, results)
	}
	if lost := results[1-won]; !errors.Is(lost, storage.ErrRoleMoved) && !errors.Is(lost, storage.ErrOrgMemberNotFound) {
		e.t.Fatalf("%s: the second change: %v, want it refused", name, lost)
	}
}

// The store does not answer: the change waits on a held row and gives up with the caller, changing nothing.
func TestMemberChangeThatGetsNoAnswerChangesNothing(t *testing.T) {
	env := newIAMEnv(t)
	person := env.member("u-hang", domain.OrgRoleViewer)
	holder := env.mustBegin()
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.Exec(`SELECT 1 FROM org_members WHERE org_id = $1 AND user_id = $2 FOR UPDATE`, writeOrgID, person); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(env.ctx(), 500*time.Millisecond)
	defer cancel()
	err := env.store.UpdateOrgMemberRole(ctx, env.seen(env.owner, person, "viewer"), domain.OrgRoleAdmin)
	if err == nil || errors.Is(err, storage.ErrRoleMoved) {
		t.Fatalf("no answer: %v, want the store's failure", err)
	}
	if got := env.rowRole(person); got != "viewer" {
		t.Fatalf("role = %q after no answer", got)
	}
}

// The role seen in one organization says nothing about another.
func TestSeenRoleIsComparedInItsOwnOrganization(t *testing.T) {
	env := newIAMEnv(t)
	person := env.member("u-two-orgs", domain.OrgRoleViewer)
	seedOrgWithOwner(t, env.store, "org-other-seen", env.owner)
	if err := env.store.AddOrgMember(env.ctx(), &domain.OrgMember{OrgID: "org-other-seen", UserID: person, Role: domain.OrgRoleAdmin, AddedBy: env.owner}); err != nil {
		t.Fatal(err)
	}
	other := env.seen(env.owner, person, "viewer")
	other.OrgID = "org-other-seen"
	env.wantMoved("the other org's role", env.store.UpdateOrgMemberRole(env.ctx(), other, domain.OrgRoleDeveloper), person, "viewer")
	if err := env.store.UpdateOrgMemberRole(env.ctx(), env.seen(env.owner, person, "viewer"), domain.OrgRoleDeveloper); err != nil {
		t.Fatalf("own org: %v", err)
	}
}

// Attach, detach and the removal of a person without a member row are refused from an old list too.
func TestPolicyChangeFromAnOldListIsRefused(t *testing.T) {
	env := newIAMEnv(t)
	person := env.member("u-policies", domain.OrgRoleViewer)
	policy := storage.PolicyRef{CustomID: env.policy("deny-seen", true)}
	admin := storage.PolicyRef{Managed: "AdminAccess"}
	attach := func(seen string, ref storage.PolicyRef) error {
		change := env.attachment(env.owner, person, ref, "*")
		change.SeenRole = seen
		return env.store.AttachPolicy(env.ctx(), change)
	}
	detach := func(seen string, ref storage.PolicyRef) error {
		change := env.attachment(env.owner, person, ref, "*")
		change.SeenRole = seen
		return env.store.DetachPolicy(env.ctx(), change)
	}
	env.wantMoved("attach seen admin", attach("admin", admin), person, "viewer")
	env.wantMoved("detach seen admin", detach("admin", storage.PolicyRef{Managed: "ViewerAccess"}), person, "viewer")
	// A deny takes the member row: the person is listed as custom from here on.
	if err := attach("viewer", policy); err != nil {
		t.Fatalf("attach with the seen role: %v", err)
	}
	env.wantMoved("attach seen viewer, now custom", attach("viewer", admin), person, "")
	env.wantMoved("remove seen viewer, now custom", env.store.RemovePrincipal(env.ctx(), env.seen(env.owner, person, "viewer")), person, "")
	if err := detach("custom", policy); err != nil {
		t.Fatalf("detach with custom: %v", err)
	}
	env.wantMoved("remove seen custom, now viewer", env.store.RemoveOrgMember(env.ctx(), env.seen(env.owner, person, "custom")), person, "viewer")
}

// Somebody who holds a deny is listed as custom before and after their org-wide policy is changed, so the
// older page is told apart by that policy.
func TestAnOldPageGivesACustomPersonNothingBack(t *testing.T) {
	env := newIAMEnv(t)
	bob := env.member("u-custom-old-page", domain.OrgRoleAdmin)
	env.mustAttach(bob, storage.PolicyRef{CustomID: env.policy("seen-deny", true)}, "*")
	send := func(call func(context.Context, storage.AttachmentChange) error, seen, policy string) error {
		change := env.attachment(env.owner, bob, storage.PolicyRef{Managed: policy}, "*")
		change.SeenRole = seen
		return call(env.ctx(), change)
	}
	if err := send(env.store.AttachPolicy, "custom:AdminAccess", "ViewerAccess"); err != nil {
		t.Fatal("lower:", err)
	}
	for what, err := range map[string]error{
		"attach": send(env.store.AttachPolicy, "custom:AdminAccess", "DeveloperAccess"),
		"detach": send(env.store.DetachPolicy, "custom:AdminAccess", "ViewerAccess"),
	} {
		if !errors.Is(err, storage.ErrRoleMoved) {
			t.Errorf("%s from the old page: %v, want ErrRoleMoved", what, err)
		}
	}
	// The page read again takes the policy away; what an even older page saw is refused then too.
	if err := send(env.store.DetachPolicy, "custom:ViewerAccess", "ViewerAccess"); err != nil {
		t.Fatal("detach:", err)
	}
	if err := send(env.store.AttachPolicy, "custom:ViewerAccess", "AdminAccess"); !errors.Is(err, storage.ErrRoleMoved) {
		t.Errorf("attach after the detach: %v, want ErrRoleMoved", err)
	}
	if err := send(env.store.AttachPolicy, "custom:", "AdminAccess"); err != nil {
		t.Errorf("attach from the page as it is now: %v", err)
	}
}

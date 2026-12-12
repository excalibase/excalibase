//go:build integration

package postgres

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func TestPolicyLifecycle(t *testing.T) {
	env := newIAMEnv(t)
	created, err := env.store.CreatePolicy(env.ctx(), storage.PolicyDraft{OrgID: writeOrgID, Name: "reader", Document: []byte(allowDocument), CreatedBy: env.owner})
	if err != nil || created.Version != 1 || created.DenyBearing || created.CreatedBy != env.owner {
		t.Fatalf("create = %+v, %v", created, err)
	}
	if _, err := env.store.CreatePolicy(env.ctx(), storage.PolicyDraft{OrgID: writeOrgID, Name: "reader", Document: []byte(allowDocument), CreatedBy: env.owner}); !errors.Is(err, storage.ErrPolicyNameTaken) {
		t.Fatalf("same name twice = %v", err)
	}
	var documentErr *iam.DocumentError
	if _, err := env.store.CreatePolicy(env.ctx(), storage.PolicyDraft{OrgID: writeOrgID, Name: "bad", Document: []byte(`{"version":1,"statements":[{"effect":"maybe"}]}`), CreatedBy: env.owner}); !errors.As(err, &documentErr) {
		t.Fatalf("a bad document = %v, want the engine's DocumentError", err)
	}
	if got := countRows(t, env.store, "iam_policies"); got != 1 {
		t.Fatalf("a refused create left %d rows", got)
	}
	edited, err := env.store.EditPolicy(env.ctx(), env.policyChange(created.ID), []byte(`{"version":1,"statements":[{"effect":"allow","actions":["app:List"],"resources":["*"]}]}`))
	if err != nil || edited.Version != 2 {
		t.Fatalf("edit = %+v, %v", edited, err)
	}
	if _, err := env.store.EditPolicy(env.ctx(), env.policyChange(created.ID), []byte(`{"version":1,"statements":[{"effect":"nope"}]}`)); !errors.As(err, &documentErr) {
		t.Fatalf("a bad edit = %v", err)
	}
	seedOrgWithOwner(t, env.store, "org-other", env.owner)
	if _, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: "org-other", ActorID: env.owner, PolicyID: created.ID}, []byte(allowDocument)); !errors.Is(err, storage.ErrPolicyNotFound) {
		t.Fatalf("edit through another org = %v", err)
	}
	if listed, err := env.store.ListPolicies(env.ctx(), writeOrgID); err != nil || len(listed) != 1 || listed[0].Version != 2 {
		t.Fatalf("list = %v, %v", listed, err)
	}
	holder := env.member("u-holder", domain.OrgRoleViewer)
	env.mustAttach(holder, customOf(created.ID), iam.ScopeAll)
	if err := env.store.DeletePolicy(env.ctx(), env.policyChange(created.ID)); !errors.Is(err, storage.ErrPolicyAttached) {
		t.Fatalf("delete of an attached policy = %v", err)
	}
	env.mustDetach(holder, customOf(created.ID), iam.ScopeAll)
	if err := env.store.DeletePolicy(env.ctx(), env.policyChange(created.ID)); err != nil {
		t.Fatal(err)
	}
	if err := env.store.DeletePolicy(env.ctx(), env.policyChange(created.ID)); !errors.Is(err, storage.ErrPolicyNotFound) {
		t.Fatalf("delete twice = %v", err)
	}
}

func TestDenyBearingIsFixedAtCreation(t *testing.T) {
	env := newIAMEnv(t)
	plain, denying := env.policy("plain", false), env.policy("denying", true)
	if _, err := env.store.EditPolicy(env.ctx(), env.policyChange(plain), []byte(denyDocument)); !errors.Is(err, storage.ErrPolicyDenyFlagChanged) {
		t.Fatalf("adding the first deny = %v", err)
	}
	if _, err := env.store.EditPolicy(env.ctx(), env.policyChange(denying), []byte(allowDocument)); !errors.Is(err, storage.ErrPolicyDenyFlagChanged) {
		t.Fatalf("removing the last deny = %v", err)
	}
	other := `{"version":1,"statements":[{"effect":"deny","actions":["app:Delete"],"resources":["*"]}]}`
	if edited, err := env.store.EditPolicy(env.ctx(), env.policyChange(denying), []byte(other)); err != nil || !edited.DenyBearing || edited.Version != 2 {
		t.Fatalf("a deny policy edited to another deny = %+v, %v", edited, err)
	}
	if countRows(t, env.store, "iam_policies WHERE version <> 1 AND id = '"+plain+"'") != 0 {
		t.Fatal("a refused edit bumped the version")
	}
}

func TestPolicyLimitHoldsUnderConcurrentCreates(t *testing.T) {
	env := newIAMEnv(t)
	for i := range storage.MaxPoliciesPerOrg - 5 {
		env.policy(fmt.Sprintf("seed-%d", i), false)
	}
	var created, refused, other int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := env.store.CreatePolicy(env.ctx(), storage.PolicyDraft{OrgID: writeOrgID, Name: fmt.Sprintf("race-%d", i), Document: []byte(allowDocument), CreatedBy: env.owner})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				created++
			case errors.Is(err, storage.ErrPolicyLimitReached):
				refused++
			default:
				other++
			}
		}()
	}
	wg.Wait()
	if created != 5 || refused != 15 || other != 0 || countRows(t, env.store, "iam_policies") != storage.MaxPoliciesPerOrg {
		t.Fatalf("created %d, refused %d, other %d", created, refused, other)
	}
}

func TestAttachmentLimitHoldsUnderConcurrentAttaches(t *testing.T) {
	env := newIAMEnv(t)
	person := env.member("u-busy", domain.OrgRoleViewer)
	actor := env.rowTwoPerson("u-actor")
	ids := make([]string, 14)
	for i := range ids {
		ids[i] = env.policy(fmt.Sprintf("p-%d", i), false)
	}
	// With no owner row to lock, only the person's own lock keeps the count honest.
	mustExec(t, env.store, `DELETE FROM org_members WHERE org_id = $1 AND role = 'owner'`, writeOrgID)
	var wg sync.WaitGroup
	results := make(chan error, len(ids))
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- env.store.AttachPolicy(env.ctx(), env.attachment(actor, person, customOf(id), iam.ScopeAll))
		}()
	}
	wg.Wait()
	close(results)
	refused := 0
	for err := range results {
		if errors.Is(err, storage.ErrAttachmentLimit) {
			refused++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if held := len(attachmentsOf(t, env.store, writeOrgID, person)); held != storage.MaxAttachmentsPerPerson || refused != 5 {
		t.Fatalf("held %d, refused %d", held, refused)
	}
}

func TestSecondOrgWideManagedRoleReplacesTheFirst(t *testing.T) {
	env := newIAMEnv(t)
	viewer := env.member("u-viewer", domain.OrgRoleViewer)
	env.mustAttach(viewer, managedOf(adminPolicy), iam.ScopeAll)
	if got := env.rowRole(viewer); got != domain.OrgRoleAdmin {
		t.Fatalf("role after attaching AdminAccess = %q", got)
	}
	wantAttachments(t, env.store, writeOrgID, viewer, mirrorOf(adminPolicy))
	if err := env.attach(viewer, managedOf(adminPolicy), iam.ScopeAll); !errors.Is(err, storage.ErrAttachmentExists) {
		t.Fatalf("the same role twice = %v", err)
	}

	denier := env.policy("denier", true)
	env.mustAttach(viewer, customOf(denier), iam.ScopeAll)
	env.mustAttach(viewer, managedOf(developerPolicy), iam.ScopeAll)
	wantAttachments(t, env.store, writeOrgID, viewer, iamPolicySource(denier), iamPolicySource(developerPolicy))
	if got := env.rowRole(viewer); got != "" {
		t.Fatalf("a person with a deny keeps the row %q", got)
	}
}

func TestRowMoveFollowsTheRollbackTable(t *testing.T) {
	env := newIAMEnv(t)
	person := env.member("u-mover", domain.OrgRoleDeveloper)
	extra, denier := env.policy("extra", false), env.policy("denier", true)
	env.mustAttach(person, customOf(extra), projectScope)
	wantAttachments(t, env.store, writeOrgID, person, mirrorOf(developerPolicy), iamSource+":"+extra+":"+projectScope)

	env.mustAttach(person, customOf(denier), iam.ScopeAll) // row 1 to row 2
	wantAttachments(t, env.store, writeOrgID, person, iamPolicySource(developerPolicy), iamPolicySource(denier), iamSource+":"+extra+":"+projectScope)
	if env.rowRole(person) != "" {
		t.Fatal("row 2 keeps a member row")
	}
	env.mustDetach(person, customOf(denier), iam.ScopeAll) // row 2 back to row 1
	wantAttachments(t, env.store, writeOrgID, person, mirrorOf(developerPolicy), iamSource+":"+extra+":"+projectScope)
	if env.rowRole(person) != domain.OrgRoleDeveloper {
		t.Fatal("row 1 lost its member row")
	}

	env.mustDetach(person, managedOf(developerPolicy), iam.ScopeAll) // row 1 to row 3
	wantAttachments(t, env.store, writeOrgID, person, iamSource+":"+extra+":"+projectScope)
	if env.rowRole(person) != "" {
		t.Fatal("row 3 keeps a member row")
	}
	env.mustAttach(person, managedOf(viewerPolicy), iam.ScopeAll) // row 3 to row 1
	if env.rowRole(person) != domain.OrgRoleViewer {
		t.Fatal("a role given to a rowless person made no member row")
	}
}

func TestRowlessPrincipalsAreListedAndRemovableWithFlagOff(t *testing.T) {
	env := newIAMEnv(t)
	denier := env.policy("denier", true)
	denied := env.member("u-denied", domain.OrgRoleAdmin)
	env.mustAttach(denied, customOf(denier), iam.ScopeAll)
	scoped := env.member("u-scoped", domain.OrgRoleViewer)
	env.mustAttach(scoped, customOf(env.policy("denier-two", true)), iam.ScopeAll)
	env.mustAttach(scoped, managedOf(viewerPolicy), projectScope)

	listed, err := env.store.ListRowlessPrincipals(env.ctx(), writeOrgID)
	if err != nil || len(listed) != 2 || listed[0].UserID != denied || listed[0].Attachments != 2 || listed[1].UserID != scoped {
		t.Fatalf("rowless = %+v, %v", listed, err)
	}
	if err := env.store.RemoveOrgMember(env.ctx(), env.change(env.owner, denied)); !errors.Is(err, storage.ErrOrgMemberNotFound) {
		t.Fatalf("today's removal of a rowless person = %v, want it unchanged", err)
	}
	for _, person := range []string{denied, scoped} {
		if err := env.store.RemovePrincipal(env.ctx(), env.change(env.owner, person)); err != nil {
			t.Fatalf("remove %s: %v", person, err)
		}
	}
	if listed, _ := env.store.ListRowlessPrincipals(env.ctx(), writeOrgID); len(listed) != 0 {
		t.Fatalf("still listed: %+v", listed)
	}
	if err := env.store.RemovePrincipal(env.ctx(), env.change(env.owner, denied)); !errors.Is(err, storage.ErrOrgMemberNotFound) {
		t.Fatalf("removing nobody = %v", err)
	}
	row1 := env.member("u-row1", domain.OrgRoleDeveloper)
	env.mustAttach(row1, managedOf(viewerPolicy), projectScope)
	if err := env.store.RemovePrincipal(env.ctx(), env.change(env.owner, row1)); err != nil {
		t.Fatal(err)
	}
	wantAttachments(t, env.store, writeOrgID, row1)
}

func TestRoleChangeOfARowTwoPersonReplacesTheirManagedAttachment(t *testing.T) {
	env := newIAMEnv(t)
	person := env.member("u-r2", domain.OrgRoleAdmin)
	denier := env.policy("denier", true)
	env.mustAttach(person, customOf(denier), iam.ScopeAll)
	if err := env.store.ChangePrincipalRole(env.ctx(), env.change(env.owner, person), domain.OrgRoleViewer); err != nil {
		t.Fatal(err)
	}
	wantAttachments(t, env.store, writeOrgID, person, iamPolicySource(viewerPolicy), iamPolicySource(denier))
	stranger := env.outsider("u-none")
	if err := env.store.ChangePrincipalRole(env.ctx(), env.change(env.owner, stranger), domain.OrgRoleViewer); !errors.Is(err, storage.ErrOrgMemberNotFound) {
		t.Fatalf("a role for nobody = %v", err)
	}
	if err := env.store.ChangePrincipalRole(env.ctx(), env.change(env.owner, person), "root"); !errors.Is(err, storage.ErrRoleInvalid) {
		t.Fatalf("an unknown role = %v", err)
	}
}

func TestInviteAcceptedWithFlagOffClearsLeftovers(t *testing.T) {
	env := newIAMEnv(t)
	person := env.member("u-back", domain.OrgRoleAdmin)
	env.mustAttach(person, customOf(env.policy("denier", true)), iam.ScopeAll)
	if err := env.store.AddOrgMember(env.ctx(), &domain.OrgMember{OrgID: writeOrgID, UserID: person, Role: domain.OrgRoleViewer, AddedBy: person}); err != nil {
		t.Fatal(err)
	}
	wantAttachments(t, env.store, writeOrgID, person, mirrorOf(viewerPolicy))
}

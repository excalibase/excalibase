//go:build integration

package postgres

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-555: two owners demoting each other at once leave exactly one owner. Whichever goes first, the
// accountable one stays: as the last owner, or because ownership was not transferred.
func TestConcurrentOwnerDemotionsKeepAnOwner(t *testing.T) {
	store, alice := setupOrgTest(t)
	ctx := uncheckedCtx()
	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-a", "org-a", alice, domain.Free), 0); err != nil {
		t.Fatalf("create: %v", err)
	}
	addInvitee(t, store, "bob")
	if err := store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-a", UserID: "bob", Role: domain.OrgRoleOwner, AddedBy: "bob"}); err != nil {
		t.Fatalf("second owner: %v", err)
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	owners := []string{alice, "bob"}
	for i, id := range owners {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			other := storage.MemberChange{OrgID: "org-a", ActorID: owners[1-i], UserID: id}
			errs[i] = store.UpdateOrgMemberRole(ctx, other, domain.OrgRoleAdmin)
		}(i, id)
	}
	wg.Wait()

	refused := 0
	for _, err := range errs {
		if errors.Is(err, storage.ErrLastOwner) || errors.Is(err, storage.ErrAccountableOwner) {
			refused++
		} else if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if refused != 1 || errs[0] == nil {
		t.Fatalf("refusals = %d, want exactly 1, of the accountable owner's demotion (errs %v)", refused, errs)
	}
	if member, err := store.GetOrgMember(ctx, "org-a", alice); err != nil || member == nil || member.Role != domain.OrgRoleOwner {
		t.Fatalf("the accountable owner afterwards: %+v %v", member, err)
	}
}

// EXC-444: an owner's membership is changed only by an owner.
func TestChangeOrgMemberRefusesANonOwnerActingOnAnOwner(t *testing.T) {
	store, alice := setupOrgTest(t)
	ctx := uncheckedCtx()
	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-a", "org-a", alice, domain.Free), 0); err != nil {
		t.Fatalf("create: %v", err)
	}
	for id, role := range map[string]string{"bob": domain.OrgRoleOwner, "carol": domain.OrgRoleAdmin} {
		addInvitee(t, store, id)
		if err := store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-a", UserID: id, Role: role, AddedBy: id}); err != nil {
			t.Fatalf("add %s: %v", id, err)
		}
	}
	for _, actor := range []string{"carol", "nobody"} {
		onBob := storage.MemberChange{OrgID: "org-a", ActorID: actor, UserID: "bob"}
		if err := store.UpdateOrgMemberRole(ctx, onBob, domain.OrgRoleViewer); !errors.Is(err, storage.ErrOwnerOnly) {
			t.Errorf("%s demotes an owner: got %v", actor, err)
		}
		if err := store.RemoveOrgMember(ctx, onBob); !errors.Is(err, storage.ErrOwnerOnly) {
			t.Errorf("%s removes an owner: got %v", actor, err)
		}
	}
	if bob, err := store.GetOrgMember(ctx, "org-a", "bob"); err != nil || bob == nil || bob.Role != domain.OrgRoleOwner {
		t.Fatalf("bob after the refusals: %+v %v", bob, err)
	}
	byAlice := storage.MemberChange{OrgID: "org-a", ActorID: alice, UserID: "bob"}
	if err := store.UpdateOrgMemberRole(ctx, byAlice, domain.OrgRoleAdmin); err != nil {
		t.Fatalf("an owner demotes an owner: %v", err)
	}
	carolOnBob := storage.MemberChange{OrgID: "org-a", ActorID: "carol", UserID: "bob"}
	if err := store.RemoveOrgMember(ctx, carolOnBob); err != nil {
		t.Fatalf("an admin removes a former owner: %v", err)
	}
}

// An owner whose demotion is still uncommitted acts on another owner: the
// change waits for the demotion and is then refused, because the roles are
// read under the same row locks the demotion holds.
func TestOwnerBeingDemotedWaitsAndIsThenRefusedOnAnotherOwner(t *testing.T) {
	store, alice := setupOrgTest(t)
	ctx := uncheckedCtx()
	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-a", "org-a", alice, domain.Free), 0); err != nil {
		t.Fatalf("create: %v", err)
	}
	for _, id := range []string{"bob", "carol"} {
		addInvitee(t, store, id)
		if err := store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-a", UserID: id, Role: domain.OrgRoleOwner, AddedBy: id}); err != nil {
			t.Fatalf("add %s: %v", id, err)
		}
	}
	demotion, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = demotion.Rollback() }()
	if _, err := demotion.ExecContext(ctx, `UPDATE org_members SET role = 'viewer' WHERE org_id = 'org-a' AND user_id = 'bob'`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		bobOnCarol := storage.MemberChange{OrgID: "org-a", ActorID: "bob", UserID: "carol"}
		done <- store.UpdateOrgMemberRole(ctx, bobOnCarol, domain.OrgRoleViewer)
	}()
	waitForALockWaiter(t, store, done)
	if err := demotion.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, storage.ErrOwnerOnly) {
		t.Fatalf("demoted bob on carol: got %v, want ErrOwnerOnly", err)
	}
	carol, err := store.GetOrgMember(ctx, "org-a", "carol")
	if err != nil || carol == nil || carol.Role != domain.OrgRoleOwner {
		t.Fatalf("carol: %+v %v", carol, err)
	}
}

// waitForALockWaiter returns once a session waits on a lock, and fails when
// the change finished without waiting or never blocked.
func waitForALockWaiter(t *testing.T, store *Store, done <-chan error) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		if err := store.db.QueryRowContext(uncheckedCtx(), `SELECT count(*) FROM pg_locks WHERE NOT granted`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("the change did not wait for the open demotion: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	t.Fatal("the change never blocked")
}

func TestOrgMemberChangesNameAMissingMember(t *testing.T) {
	store, alice := setupOrgTest(t)
	ctx := uncheckedCtx()
	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-a", "org-a", alice, domain.Free), 0); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := store.UpdateOrgMemberRole(ctx, storage.MemberChange{OrgID: "org-a", ActorID: alice, UserID: "ghost"}, domain.OrgRoleAdmin); !errors.Is(err, storage.ErrOrgMemberNotFound) {
		t.Errorf("update: got %v", err)
	}
	if err := store.RemoveOrgMember(ctx, storage.MemberChange{OrgID: "org-a", ActorID: alice, UserID: "ghost"}); !errors.Is(err, storage.ErrOrgMemberNotFound) {
		t.Errorf("remove: got %v", err)
	}
	if err := store.RemoveOrgMember(ctx, storage.MemberChange{OrgID: "org-a", ActorID: alice, UserID: alice}); !errors.Is(err, storage.ErrLastOwner) {
		t.Errorf("remove last owner: got %v", err)
	}
}

func TestAddProjectMemberReportsDuplicatesAndUnknownUsers(t *testing.T) {
	store, alice := setupOrgTest(t)
	ctx := uncheckedCtx()
	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-a", "org-a", alice, domain.Free), 0); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := store.Create(instanceRow("p1", "org-a")); err != nil {
		t.Fatalf("create project: %v", err)
	}
	member := &domain.ProjectMember{ProjectID: "p1", OrgID: "org-a", UserID: alice, Role: domain.ProjectRoleViewer, AddedBy: alice}
	if err := store.AddProjectMember(ctx, member); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := store.AddProjectMember(ctx, member); !errors.Is(err, storage.ErrProjectMemberExists) {
		t.Errorf("duplicate: got %v", err)
	}
	ghost := &domain.ProjectMember{ProjectID: "p1", OrgID: "org-a", UserID: "ghost", Role: domain.ProjectRoleViewer, AddedBy: alice}
	if err := store.AddProjectMember(ctx, ghost); !errors.Is(err, storage.ErrUserNotFound) {
		t.Errorf("unknown user: got %v", err)
	}
	lost := &domain.ProjectMember{ProjectID: "no-such-project", OrgID: "org-a", UserID: alice, Role: domain.ProjectRoleViewer, AddedBy: alice}
	if err := store.AddProjectMember(ctx, lost); !errors.Is(err, storage.ErrProjectNotFound) {
		t.Errorf("a database that does not exist: got %v", err)
	}
}

// twoOwners is an org whose accountable owner is alice, with bob as a second owner.
func twoOwners(t *testing.T) (*iamEnv, string) {
	t.Helper()
	env := newIAMEnv(t)
	return env, env.member("u-bob", domain.OrgRoleOwner)
}

func TestAccountableOwnerIsNotRemovedOrDemoted(t *testing.T) {
	env, bob := twoOwners(t)
	for _, actor := range []string{bob, env.owner} {
		onOwner := env.change(actor, env.owner)
		wantRefusal(t, actor+" removes", env.store.RemoveOrgMember(env.ctx(), onOwner), storage.ErrAccountableOwner)
		wantRefusal(t, actor+" demotes", env.store.UpdateOrgMemberRole(env.ctx(), onOwner, domain.OrgRoleAdmin), storage.ErrAccountableOwner)
	}
	if role := env.rowRole(env.owner); role != domain.OrgRoleOwner {
		t.Fatalf("the accountable owner is %q", role)
	}
	// After a transfer the former owner is anyone.
	mustExec(t, env.store, `UPDATE orgs SET owner_id = $1 WHERE id = $2`, bob, writeOrgID)
	if err := env.store.RemoveOrgMember(env.ctx(), env.change(bob, env.owner)); err != nil {
		t.Fatalf("removing the former accountable owner = %v", err)
	}
}

// An organization changed before the rule held may have an accountable owner below Owner: they still
// cannot be taken out of it, and can be made an Owner again.
func TestAccountableOwnerBelowOwnerStaysAMember(t *testing.T) {
	env, bob := twoOwners(t)
	mustExec(t, env.store, `UPDATE org_members SET role = $1 WHERE org_id = $2 AND user_id = $3`, domain.OrgRoleAdmin, writeOrgID, env.owner)
	onOwner := env.change(bob, env.owner)
	denier := env.policy("denier", true)
	wantRefusal(t, "member removal", env.store.RemoveOrgMember(env.ctx(), onOwner), storage.ErrAccountableOwner)
	wantRefusal(t, "principal removal", env.store.RemovePrincipal(env.ctx(), onOwner), storage.ErrAccountableOwner)
	wantRefusal(t, "detaching the role",
		env.store.DetachPolicy(env.ctx(), env.attachment(bob, env.owner, managedOf(adminPolicy), iam.ScopeAll)), storage.ErrAccountableOwner)
	wantRefusal(t, "a deny that drops the member row",
		env.store.AttachPolicy(env.ctx(), env.attachment(bob, env.owner, customOf(denier), iam.ScopeAll)), storage.ErrAccountableOwner)
	if role := env.rowRole(env.owner); role != domain.OrgRoleAdmin {
		t.Fatalf("the accountable owner is %q", role)
	}
	if err := env.store.ChangePrincipalRole(env.ctx(), onOwner, domain.OrgRoleOwner); err != nil {
		t.Fatalf("making them an owner again = %v", err)
	}
}

// A removal that starts while a transfer to its target is uncommitted waits, then is refused.
func TestRemovalWaitsForATransferInFlight(t *testing.T) {
	env, bob := twoOwners(t)
	transfer, err := env.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transfer.Rollback() }()
	if _, err := transfer.Exec(`SELECT 1 FROM orgs WHERE id = $1 FOR UPDATE`, writeOrgID); err != nil {
		t.Fatal(err)
	}
	if _, err := transfer.Exec(`UPDATE orgs SET owner_id = $1 WHERE id = $2`, bob, writeOrgID); err != nil {
		t.Fatal(err)
	}
	removed := make(chan error, 1)
	go func() { removed <- env.store.RemoveOrgMember(env.ctx(), env.change(env.owner, bob)) }()
	select {
	case err := <-removed:
		t.Fatalf("the removal did not wait: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := transfer.Commit(); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "removing the new accountable owner", <-removed, storage.ErrAccountableOwner)
}

// An accountable owner who holds attachments alone, a deny among them, cannot be given the Owner role beside it.
func TestAccountableOwnerTakesNoOwnerRoleBesideADeny(t *testing.T) {
	env, bob := twoOwners(t)
	denier := env.policy("denier", true)
	mustExec(t, env.store, `UPDATE orgs SET owner_id = $1 WHERE id = $2`, bob, writeOrgID)
	env.mustAttach(env.owner, customOf(denier), iam.ScopeAll)
	mustExec(t, env.store, `UPDATE orgs SET owner_id = $1 WHERE id = $2`, env.owner, writeOrgID)
	wantRefusal(t, "an owner role beside the deny",
		env.store.ChangePrincipalRole(env.ctx(), env.change(bob, env.owner), domain.OrgRoleOwner), storage.ErrAccountableOwner)
}

//go:build integration

package postgres

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func ownedOrg(id, slug, owner string, tier domain.TierType) *domain.Org {
	return &domain.Org{ID: id, Name: id, Slug: slug, Tier: tier, OwnerID: owner}
}

// The org and its owner's membership land together: an org nobody owns can
// never be left behind.
func TestCreateOrgWithOwnerAddsTheOwnerMembership(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-a", "org-a", userID, domain.Free), 1); err != nil {
		t.Fatalf("CreateOrgWithOwner: %v", err)
	}
	member, err := store.GetOrgMember(ctx, "org-a", userID)
	if err != nil || member.Role != domain.OrgRoleOwner {
		t.Fatalf("owner membership = %+v, %v", member, err)
	}
}

func TestCreateOrgWithOwnerRefusesASecondFreeOrg(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-a", "org-a", userID, domain.Free), 1); err != nil {
		t.Fatalf("first: %v", err)
	}
	err := store.CreateOrgWithOwner(ctx, ownedOrg("org-b", "org-b", userID, domain.Free), 1)
	if !errors.Is(err, storage.ErrFreeOrgLimitReached) {
		t.Fatalf("second free org: got %v, want ErrFreeOrgLimitReached", err)
	}
	if org, _ := store.FindOrgByID(ctx, "org-b"); org != nil {
		t.Fatal("the refused org was written")
	}
}

// A paid org does not use the free allowance, and a free org that was
// upgraded gives it back.
func TestCreateOrgWithOwnerCountsOnlyFreeOrgs(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-a", "org-a", userID, domain.Free), 1); err != nil {
		t.Fatalf("first: %v", err)
	}
	upgraded, _ := store.FindOrgByID(ctx, "org-a")
	upgraded.Tier = domain.Standard
	if err := store.UpdateOrg(ctx, upgraded); err != nil {
		t.Fatalf("UpdateOrg: %v", err)
	}
	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-b", "org-b", userID, domain.Free), 1); err != nil {
		t.Fatalf("free org after the first was upgraded: %v", err)
	}
}

// The allowance belongs to the creator: handing the org's ownership to
// someone else and leaving does not free it.
func TestCreateOrgWithOwnerCountsOrgsTheUserCreatedAndLeft(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-a", "org-a", userID, domain.Free), 1); err != nil {
		t.Fatalf("first: %v", err)
	}
	// The last owner cannot leave (EXC-555), so a second owner takes over first.
	addInvitee(t, store, "next-owner")
	if err := store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-a", UserID: "next-owner", Role: domain.OrgRoleOwner, AddedBy: "next-owner"}); err != nil {
		t.Fatalf("second owner: %v", err)
	}
	leftBeforeItWasRefused(t, store, "org-a", userID)
	err := store.CreateOrgWithOwner(ctx, ownedOrg("org-b", "org-b", userID, domain.Free), 1)
	if !errors.Is(err, storage.ErrFreeOrgLimitReached) {
		t.Fatalf("got %v, want ErrFreeOrgLimitReached", err)
	}
}

func TestCreateOrgWithOwnerReportsATakenSlug(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()
	addInvitee(t, store, "other-user")

	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-a", "taken", userID, domain.Free), 1); err != nil {
		t.Fatalf("first: %v", err)
	}
	err := store.CreateOrgWithOwner(ctx, ownedOrg("org-b", "taken", "other-user", domain.Free), 1)
	if !errors.Is(err, storage.ErrOrgSlugTaken) {
		t.Fatalf("got %v, want ErrOrgSlugTaken", err)
	}
}

// Concurrent creates by one user are serialized: exactly one free org lands.
func TestCreateOrgWithOwnerHoldsTheCapUnderConcurrency(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	const attempts = 8
	var wg sync.WaitGroup
	results := make(chan error, attempts)
	for i := range attempts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("org-%d", i)
			results <- store.CreateOrgWithOwner(ctx, ownedOrg(id, id, userID, domain.Free), 1)
		}(i)
	}
	wg.Wait()
	close(results)
	created := 0
	for err := range results {
		switch {
		case err == nil:
			created++
		case !errors.Is(err, storage.ErrFreeOrgLimitReached):
			t.Errorf("unexpected error: %v", err)
		}
	}
	if created != 1 {
		t.Fatalf("%d free orgs created, want exactly 1", created)
	}
}

func TestEnsurePersonalOrgCreatesOneOwnedOrg(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	created, err := store.EnsurePersonalOrg(ctx, ownedOrg("personal", "alice", userID, domain.Free))
	if err != nil || !created {
		t.Fatalf("EnsurePersonalOrg = %v, %v", created, err)
	}
	orgs, _ := store.FindOrgsByUser(ctx, userID)
	if len(orgs) != 1 || orgs[0].ID != "personal" || orgs[0].Tier != domain.Free {
		t.Fatalf("orgs = %+v", orgs)
	}
	if member, err := store.GetOrgMember(ctx, "personal", userID); err != nil || member.Role != domain.OrgRoleOwner {
		t.Fatalf("owner membership = %+v, %v", member, err)
	}

	again, err := store.EnsurePersonalOrg(ctx, ownedOrg("personal-2", "alice-2", userID, domain.Free))
	if err != nil || again {
		t.Fatalf("second ensure = %v, %v; want no new org", again, err)
	}
}

// A user who already created an org, of any plan, gets no extra one.
func TestEnsurePersonalOrgLeavesAUserWhoCreatedAnOrg(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	if err := store.CreateOrgWithOwner(ctx, ownedOrg("team", "team", userID, domain.Standard), 1); err != nil {
		t.Fatalf("CreateOrgWithOwner: %v", err)
	}
	created, err := store.EnsurePersonalOrg(ctx, ownedOrg("personal", "alice", userID, domain.Free))
	if err != nil || created {
		t.Fatalf("EnsurePersonalOrg = %v, %v; want no new org", created, err)
	}
}

// A user who is only a member of someone else's org still gets their own.
func TestEnsurePersonalOrgCreatesOneForAMemberOfAnotherOrg(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()
	addInvitee(t, store, "member-user")
	if err := store.CreateOrgWithOwner(ctx, ownedOrg("team", "team", userID, domain.Free), 1); err != nil {
		t.Fatalf("CreateOrgWithOwner: %v", err)
	}
	if err := store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "team", UserID: "member-user", Role: "developer", AddedBy: "member-user"}); err != nil {
		t.Fatalf("AddOrgMember: %v", err)
	}
	created, err := store.EnsurePersonalOrg(ctx, ownedOrg("personal", "member", "member-user", domain.Free))
	if err != nil || !created {
		t.Fatalf("EnsurePersonalOrg = %v, %v", created, err)
	}
}

func TestEnsurePersonalOrgCreatesExactlyOneUnderConcurrency(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	const attempts = 8
	var wg sync.WaitGroup
	for i := range attempts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("personal-%d", i)
			if _, err := store.EnsurePersonalOrg(ctx, ownedOrg(id, id, userID, domain.Free)); err != nil {
				t.Errorf("EnsurePersonalOrg: %v", err)
			}
		}(i)
	}
	wg.Wait()
	orgs, _ := store.FindOrgsByUser(ctx, userID)
	if len(orgs) != 1 {
		t.Fatalf("%d personal orgs, want exactly 1", len(orgs))
	}
}

func TestEnsurePersonalOrgReportsATakenSlug(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()
	addInvitee(t, store, "other-user")
	if err := store.CreateOrgWithOwner(ctx, ownedOrg("team", "alice", "other-user", domain.Free), 1); err != nil {
		t.Fatalf("CreateOrgWithOwner: %v", err)
	}
	_, err := store.EnsurePersonalOrg(ctx, ownedOrg("personal", "alice", userID, domain.Free))
	if !errors.Is(err, storage.ErrOrgSlugTaken) {
		t.Fatalf("got %v, want ErrOrgSlugTaken", err)
	}
}

// The free allowance follows the account: deleting the org does not give a
// sign-in a new personal org, nor a manual create a new free one.
func TestDeletingTheOrgDoesNotResetTheFreeAllowance(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	if created, err := store.EnsurePersonalOrg(ctx, ownedOrg("personal", "alice", userID, domain.Free)); err != nil || !created {
		t.Fatalf("first personal org = %v, %v", created, err)
	}
	if err := store.DeleteOrg(ctx, "personal"); err != nil {
		t.Fatalf("DeleteOrg: %v", err)
	}

	created, err := store.EnsurePersonalOrg(ctx, ownedOrg("personal-2", "alice-2", userID, domain.Free))
	if err != nil || created {
		t.Fatalf("sign-in after delete = %v, %v; want no new org", created, err)
	}
	err = store.CreateOrgWithOwner(ctx, ownedOrg("again", "again", userID, domain.Free), 1)
	if !errors.Is(err, storage.ErrFreeOrgLimitReached) {
		t.Fatalf("free org after delete = %v, want ErrFreeOrgLimitReached", err)
	}
}

// An org whose projects still exist cannot be deleted, so none is orphaned.
func TestDeleteOrgRefusesWhileProjectsExist(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()
	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-busy", "org-busy", userID, domain.Free), 1); err != nil {
		t.Fatalf("CreateOrgWithOwner: %v", err)
	}
	if err := store.Create(instanceRow("proj-busy0001", "org-busy")); err != nil {
		t.Fatalf("seed project: %v", err)
	}

	err := store.DeleteOrg(ctx, "org-busy")
	if !errors.Is(err, storage.ErrOrgHasProjects) {
		t.Fatalf("DeleteOrg = %v, want ErrOrgHasProjects", err)
	}
	if org, _ := store.FindOrgByID(ctx, "org-busy"); org == nil {
		t.Fatal("the org must survive a refused delete")
	}
	if inst, _ := store.FindByProjectID("proj-busy0001"); inst == nil {
		t.Fatal("the project row must survive")
	}
}

// leftBeforeItWasRefused puts an organization in the state an accountable owner could leave it in before
// that was refused: owner_id names them and they are not a member.
func leftBeforeItWasRefused(t *testing.T, store *Store, orgID, userID string) {
	t.Helper()
	mustExec(t, store, `DELETE FROM org_members WHERE org_id = $1 AND user_id = $2`, orgID, userID)
}

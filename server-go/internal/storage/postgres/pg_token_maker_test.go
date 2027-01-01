//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const makerService = "svc-maker"

// serviceUser files a service account's own user row.
func (p emailChangeProbe) serviceUser(id string) {
	p.t.Helper()
	p.must(p.store.CreateUser(uncheckedCtx(), &domain.User{ID: id, Username: id, Email: id + "@svc.example.test", Role: "user", Kind: domain.UserKindService, Active: true}))
}

// asCaller is a request the caller authenticated, now acting on the service user.
func (p emailChangeProbe) asCaller(callerID, ownerID string) context.Context {
	p.t.Helper()
	ctx := p.stamped(callerID)
	owner, err := p.store.FindUserByID(uncheckedCtx(), ownerID)
	p.must(err)
	return credgen.With(ctx, owner.ID, owner.CredentialGeneration)
}

func (p emailChangeProbe) tokenFor(ctx context.Context, hash, owner string) {
	p.t.Helper()
	p.must(p.store.CreateToken(ctx, &domain.AccessToken{TokenHash: hash, TokenPrefix: "x", UserID: owner, Name: "t", Scopes: "read"}))
}

func (p emailChangeProbe) tokenCount(hash string) int {
	return p.count(`SELECT count(*) FROM access_tokens WHERE token_hash = $1`, hash)
}

func (p emailChangeProbe) tokenMaker(hash string) string {
	p.t.Helper()
	var maker *string
	p.must(p.store.db.QueryRow(`SELECT root_maker FROM access_tokens WHERE token_hash = $1`, hash).Scan(&maker))
	if maker == nil {
		return ""
	}
	return *maker
}

// A token the mover made for a service account dies with the undo of the mover's change of address;
// one another admin made for the same account, and the account's own, stay.
func TestUndo_TakesTheTokensTheMoverMadeForAServiceAccount(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.tokenFor(p.asCaller("mail-a", makerService), "by-mover", makerService)
	p.tokenFor(p.asCaller("mail-b", makerService), "by-other-admin", makerService)
	p.tokenFor(p.stamped(makerService), "by-the-account", makerService)
	if got := p.tokenMaker("by-mover"); got != "mail-a" {
		t.Fatalf("the token the mover made records maker %q, want mail-a", got)
	}

	undone := p.undoNow("mail-a")
	if p.tokenCount("by-mover") != 0 {
		t.Fatal("a token the mover made for a service account survived the undo")
	}
	if p.tokenCount("by-other-admin") != 1 || p.tokenCount("by-the-account") != 1 {
		t.Fatal("the undo took a token the mover did not make")
	}
	if undone.TokensEnded != 1 {
		t.Fatalf("the undo counted %d tokens ended, want 1", undone.TokensEnded)
	}
}

// A token the mover made lets the account make tokens of its own, for itself or for another account; the
// undo follows that chain.
func TestUndo_TakesTheTokensMadeWithATokenTheMoverMade(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.serviceUser("svc-child")
	p.tokenFor(p.asCaller("mail-a", makerService), "first", makerService)

	// The account signs in with that token: its request carries the token's maker.
	viaToken := credgen.WithMadeBy(p.stamped(makerService), "mail-a")
	p.tokenFor(viaToken, "for-itself", makerService)
	child, err := p.store.FindUserByID(uncheckedCtx(), "svc-child")
	p.must(err)
	forChild := credgen.With(viaToken, child.ID, child.CredentialGeneration)
	p.tokenFor(forChild, "for-child", "svc-child")
	p.tokenFor(p.asCaller("mail-b", "svc-child"), "child-by-other", "svc-child")

	p.undoNow("mail-a")
	for _, hash := range []string{"first", "for-itself", "for-child"} {
		if p.tokenCount(hash) != 0 {
			t.Fatalf("token %q, made through a token the mover made, survived the undo", hash)
		}
	}
	if p.tokenCount("child-by-other") != 1 {
		t.Fatal("the undo took a token another admin made for the child account")
	}
}

// Rotating a key keeps its maker when the account rotates it, so the undo still finds the new key; when
// another admin rotates it, that admin made the new key.
func TestUndo_ARotatedKeyKeepsItsMakerUnlessSomeoneElseRotatedIt(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.serviceUser("svc-two")
	made := func(owner, hash string) *domain.AccessToken {
		key := newKeyRow(t, owner, time.Now().Add(24*time.Hour))
		key.TokenHash = hash
		p.must(p.store.CreateAccessKeyCapped(p.asCaller("mail-a", owner), key, domain.MaxActiveAccessKeys))
		return key
	}
	byAccount := made(makerService, "key-one")
	byAdmin := made("svc-two", "key-two")

	selfRotated := newKeyRow(t, makerService, time.Now().Add(24*time.Hour))
	_, err := p.store.RotateAccessKey(p.stamped(makerService), byAccount.KeyID, selfRotated, 0, domain.MaxActiveAccessKeys)
	p.must(err)
	otherRotated := newKeyRow(t, "svc-two", time.Now().Add(24*time.Hour))
	_, err = p.store.RotateAccessKey(p.asCaller("mail-b", "svc-two"), byAdmin.KeyID, otherRotated, 0, domain.MaxActiveAccessKeys)
	p.must(err)
	if got := p.tokenMaker(selfRotated.TokenHash); got != "mail-a" {
		t.Fatalf("a key its account rotated records maker %q, want the maker of the key it replaced", got)
	}
	if got := p.tokenMaker(otherRotated.TokenHash); got != "mail-b" {
		t.Fatalf("a key another admin rotated records maker %q, want that admin", got)
	}

	p.undoNow("mail-a")
	if p.tokenCount(selfRotated.TokenHash) != 0 {
		t.Fatal("a key rotated by its account kept the mover's access after the undo")
	}
	if p.tokenCount(otherRotated.TokenHash) != 1 {
		t.Fatal("the undo took a key another admin made when they rotated the mover's key")
	}
}

// A rotation of a policy key by an admin for a service account holds the admin's row before the membership
// lock, as the admin's undo write-locks that row and then takes the same lock. Both wait on a held membership
// lock; once it is let go, neither may wait on the other until the database breaks a deadlock.
func TestRotationByAnAdminAndTheAdminsUndoDoNotWaitOnEachOther(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("org-boss")
	p.serviceUser(makerService)
	seedOrgWithOwner(t, p.store, grantsOrg, "org-boss")
	policy, err := p.store.CreatePolicy(uncheckedCtx(), storage.PolicyDraft{OrgID: grantsOrg, Name: "deploy-only", Document: []byte(allowDocument), CreatedBy: "org-boss"})
	p.must(err)
	p.addMember(grantsOrg, "mail-a", domain.OrgRoleAdmin, "org-boss")
	p.moveAddress("mail-a")
	p.addMember(grantsOrg, makerService, domain.OrgRoleDeveloper, "mail-a")
	policyKey := func() *domain.AccessToken {
		key := newKeyRow(t, makerService, time.Now().Add(24*time.Hour))
		key.PolicyRef, key.PolicyOrgID = policy.ID, grantsOrg
		return key
	}
	old := policyKey()
	p.must(p.store.CreateAccessKeyCapped(uncheckedCtx(), old, domain.MaxActiveAccessKeys))
	rotating := p.asCaller("mail-a", makerService)

	held, err := p.store.db.BeginTx(uncheckedCtx(), nil)
	p.must(err)
	defer func() { _ = held.Rollback() }()
	_, err = held.Exec(lockMemberSQL, memberLockSpace, grantsOrg+"/"+makerService)
	p.must(err)

	rotated, undone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := p.store.RotateAccessKey(rotating, old.KeyID, policyKey(), 0, domain.MaxActiveAccessKeys)
		rotated <- err
	}()
	waitForLockWaiters(t, p.store, 1)
	go func() {
		_, err := p.store.RevertStudioEmailChange(uncheckedCtx(), "revert-mail-a", "unusable", p.now.Add(time.Hour))
		undone <- err
	}()
	waitForLockWaiters(t, p.store, 2)

	released := time.Now()
	p.must(held.Commit())
	for name, done := range map[string]chan error{"rotation": rotated, "undo": undone} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("the %s failed: %v", name, err)
			}
		case <-time.After(15 * time.Second):
			t.Fatalf("the %s never finished", name)
		}
	}
	if took := time.Since(released); took > 900*time.Millisecond {
		t.Fatalf("the rotation and the undo took %v to finish: they waited on each other until the database broke the cycle", took)
	}
}

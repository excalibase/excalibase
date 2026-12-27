//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// While the accountable owner of an organization has a pending deletion, nobody new gets access to it.

const platformSender = "svc-inviter"

// servicePrincipal invites without being a member, so its invite outlives the owner's request.
func (w *world) servicePrincipal() {
	w.t.Helper()
	if err := w.pg.CreateUser(context.Background(), &domain.User{ID: platformSender, Username: platformSender,
		Email: platformSender + "@example.test", PasswordHash: "x", Role: "user", Kind: domain.UserKindService, Active: true}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) invite(token, org, sender string) {
	w.t.Helper()
	w.exec(`INSERT INTO pending_invites (org_id, email, role, invited_by, token_hash, expires_at)
		VALUES ($1, $2, 'developer', $3, $4, now() + interval '7 days')`, org, token+"@example.test", sender, token)
}

func (w *world) accept(token, user string) error {
	_, err := w.pg.AcceptPendingInvite(context.Background(), token, user, time.Now())
	return err
}

func (w *world) joined(org, user string) bool {
	w.t.Helper()
	return w.count(`SELECT count(*) FROM org_members WHERE org_id = $1 AND user_id = $2`, org, user) == 1
}

func (w *world) refusedAndUnspent(token, user string) {
	w.t.Helper()
	if err := w.accept(token, user); !errors.Is(err, storage.ErrOrgTakesNoNewPeople) {
		w.t.Fatalf("accept: %v", err)
	}
	if w.joined(orgSolo, user) || w.count(`SELECT count(*) FROM pending_invites WHERE token_hash = $1`, token) != 1 {
		w.t.Fatal("a refused accept added the person or spent the invite")
	}
}

func soloWithInvite(t *testing.T) *world {
	w := soloWithProject(t)
	w.servicePrincipal()
	w.invite("inv-late", orgSolo, platformSender)
	return w
}

func TestPendingDeletion_TheInviteIsRefusedUntilTheDeletionIsCancelled(t *testing.T) {
	w := soloWithInvite(t)
	ctx := context.Background()
	req := selfRequest(baseTime)
	if _, err := w.store.RequestDeletion(ctx, req); err != nil {
		t.Fatal(err)
	}
	w.refusedAndUnspent("inv-late", bob)
	if _, err := w.store.CancelDeletion(ctx, req.CancelHash, time.Now()); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := w.accept("inv-late", bob); err != nil || !w.joined(orgSolo, bob) {
		t.Fatalf("the same invite after the cancel: %v", err)
	}
}

func TestPendingDeletion_AStaffDeletionRefusesTheInviteToo(t *testing.T) {
	w := soloWithInvite(t)
	req := selfRequest(baseTime)
	req.RequestedBy, req.RefuseSuspended = "u-staff", false
	if _, err := w.store.RequestDeletion(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	w.refusedAndUnspent("inv-late", bob)
}

func TestPendingDeletion_AnotherOwnersOrgStillTakesPeople(t *testing.T) {
	w := soloWithInvite(t)
	w.user(carol, "user")
	w.org(orgTeam, carol, nil)
	w.invite("inv-team", orgTeam, platformSender)
	if _, err := w.store.RequestDeletion(context.Background(), selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	if err := w.accept("inv-team", bob); err != nil {
		t.Fatal(err)
	}
}

// Someone already in the organization is told that, deletion or not.
func TestPendingDeletion_AMemberAcceptingIsStillAnsweredAsAMember(t *testing.T) {
	w := soloWithInvite(t)
	if _, err := w.store.RequestDeletion(context.Background(), selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	w.exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'developer')`, orgSolo, bob)
	if err := w.accept("inv-late", bob); !errors.Is(err, storage.ErrAlreadyOrgMember) {
		t.Fatalf("got %v", err)
	}
}

// The accept reaches the organization while a request holds it: it waits, then sees the deletion.
func TestPendingDeletion_AnAcceptWaitsForARequestInFlight(t *testing.T) {
	w := soloWithInvite(t)
	request, err := w.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = request.Rollback() }()
	for _, query := range []string{
		`SELECT 1 FROM orgs WHERE owner_id = '` + alice + `' FOR UPDATE`,
		`INSERT INTO account_deletions (user_id, status, requested_by, due_at) VALUES ('` + alice + `', 'pending', 'self', now() + interval '7 days')`,
	} {
		if _, err := request.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- w.accept("inv-late", bob) }()
	w.waitForALockWait()
	if err := request.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, storage.ErrOrgTakesNoNewPeople) {
		t.Fatalf("got %v", err)
	}
}

// Both at once, many times: never both through, and neither fails for any other reason (a deadlock included).
func TestPendingDeletion_AcceptAndRequestNeverPassEachOther(t *testing.T) {
	for name, byOwner := range map[string]bool{"a platform invite": false, "the owner's own invite": true} {
		t.Run(name, func(t *testing.T) { raceAcceptAndRequest(t, byOwner) })
	}
}

func raceAcceptAndRequest(t *testing.T, byOwner bool) {
	w := newWorld(t)
	w.servicePrincipal()
	accepted, requested := 0, 0
	for i := range 60 {
		owner, guest, org, token := fmt.Sprintf("u-own%d", i), fmt.Sprintf("u-guest%d", i), fmt.Sprintf("org-%d", i), fmt.Sprintf("inv-%d", i)
		w.user(owner, "user")
		w.user(guest, "user")
		w.org(org, owner, nil)
		sender := platformSender
		if byOwner {
			sender = owner
		}
		w.invite(token, org, sender)
		req := selfRequest(baseTime)
		req.UserID, req.CancelHash = owner, accountdelete.HashToken("cancel-"+org)

		var acceptErr, requestErr error
		var both sync.WaitGroup
		start := make(chan struct{})
		both.Add(2)
		go func() { defer both.Done(); <-start; acceptErr = w.accept(token, guest) }()
		go func() {
			defer both.Done()
			<-start
			// Every other round the request starts a little later, so both orders happen.
			time.Sleep(time.Duration(i%4) * time.Millisecond)
			_, requestErr = w.store.RequestDeletion(context.Background(), req)
		}()
		close(start)
		both.Wait()

		var shared *accountdelete.SharedOrgsError
		switch {
		case acceptErr == nil && errors.As(requestErr, &shared):
			accepted++
		case requestErr == nil && (errors.Is(acceptErr, storage.ErrOrgTakesNoNewPeople) || byOwner && errors.Is(acceptErr, storage.ErrInviteInvalid)):
			requested++
			if w.joined(org, guest) {
				t.Fatalf("round %d: a refused accept added the person", i)
			}
		default:
			t.Fatalf("round %d: accept %v, request %v", i, acceptErr, requestErr)
		}
	}
	t.Logf("accept first %d, request first %d", accepted, requested)
	w.noDeadlocks()
}

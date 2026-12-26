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

// An invite accept, and what else locks users and organizations, at the same moment with the real functions.

const lockRounds = 60

// noDeadlocks fails when Postgres aborted any transaction as a deadlock, one that was run again included.
// A backend reports its count when it closes, so the idle ones are closed first.
func (w *world) noDeadlocks() {
	w.t.Helper()
	w.db.SetMaxIdleConns(0)
	defer w.db.SetMaxIdleConns(2)
	time.Sleep(1500 * time.Millisecond)
	if n := w.count(`SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()`); n != 0 {
		w.t.Fatalf("Postgres aborted %d transactions as deadlocks", n)
	}
}

// atOnce runs both, the second a little later by a different amount each round, so they meet in different places.
func atOnce(round int, first, second func()) {
	var both sync.WaitGroup
	start := make(chan struct{})
	both.Add(2)
	go func() { defer both.Done(); <-start; first() }()
	go func() {
		defer both.Done()
		<-start
		time.Sleep(time.Duration(round%8) * 500 * time.Microsecond)
		second()
	}()
	close(start)
	both.Wait()
}

// takenOver is one account that handed its organization to a helper and then had its address moved.
type takenOver struct{ account, helper, guest, org, token, undo string }

func (w *world) takeOver(i int) takenOver {
	w.t.Helper()
	ctx := uncheckedContext()
	o := takenOver{account: fmt.Sprintf("u-acc%d", i), helper: fmt.Sprintf("u-help%d", i), guest: fmt.Sprintf("u-guest%d", i),
		org: fmt.Sprintf("org-%d", i), token: fmt.Sprintf("inv-%d", i), undo: fmt.Sprintf("undo-%d", i)}
	for _, id := range []string{o.account, o.helper, o.guest} {
		w.user(id, "user")
	}
	w.org(o.org, o.account, map[string]string{o.helper: "admin"})
	_, err := w.store.TransferOwnership(ctx, o.org, o.account, o.helper)
	w.must(err)
	now := time.Now()
	ask := fmt.Sprintf("ask-%d", i)
	w.must(w.pg.CreateStudioEmailChange(ctx, &domain.StudioEmailChange{UserID: o.account, OldEmail: o.account + "@example.test",
		NewEmail: fmt.Sprintf("moved%d@example.test", i), RequestedAt: now, ExpiresAt: now.Add(time.Hour)}, ask))
	_, err = w.pg.ConfirmStudioEmailChange(ctx, o.account, ask, o.undo, now)
	w.must(err)
	return o
}

// raceAcceptAndUndo runs the accept of o's invite by user against o's undo. The undo always goes through.
func (w *world) raceAcceptAndUndo(round int, o takenOver, user string, allowed ...error) {
	w.t.Helper()
	var acceptErr, undoErr error
	atOnce(round, func() {
		_, undoErr = w.pg.RevertStudioEmailChange(uncheckedContext(), o.undo, "unusable", time.Now())
	}, func() { acceptErr = w.accept(o.token, user) })
	if undoErr != nil {
		w.t.Fatalf("round %d: undo: %v", round, undoErr)
	}
	ok := acceptErr == nil
	for _, want := range allowed {
		ok = ok || errors.Is(acceptErr, want)
	}
	if !ok {
		w.t.Fatalf("round %d: accept: %v", round, acceptErr)
	}
	if owner := w.ownerOf(o.org); owner != o.account {
		w.t.Fatalf("round %d: the org belongs to %s after the undo", round, owner)
	}
}

// The account stayed an Owner of what it handed over, and whoever took it invites someone into it.
func TestLockOrder_AnAcceptNeverBlocksTheUndoOfTheInvitersAddressChange(t *testing.T) {
	w := newWorld(t)
	for i := range lockRounds {
		o := w.takeOver(i)
		w.invite(o.token, o.org, o.account)
		w.raceAcceptAndUndo(i, o, o.guest, storage.ErrInviteInvalid)
		if w.joined(o.org, o.guest) {
			t.Fatalf("round %d: the person the invite added is still in after the undo", i)
		}
	}
	w.noDeadlocks()
}

// The account was removed and then invited back by the helper; whoever holds it accepts as the undo runs.
func TestLockOrder_AnAcceptByTheAccountNeverBlocksItsOwnUndo(t *testing.T) {
	w := newWorld(t)
	for i := range lockRounds {
		o := w.takeOver(i)
		w.must(w.pg.RemoveOrgMember(uncheckedContext(), storage.MemberChange{OrgID: o.org, ActorID: o.helper, UserID: o.account}))
		w.invite(o.token, o.org, o.helper)
		w.raceAcceptAndUndo(i, o, o.account, storage.ErrInviteInvalid, storage.ErrAlreadyOrgMember)
	}
	w.noDeadlocks()
}

func TestLockOrder_AnAcceptAndACancelBothGoThrough(t *testing.T) {
	w := newWorld(t)
	w.servicePrincipal()
	for i := range lockRounds {
		owner, guest, org, token := fmt.Sprintf("u-own%d", i), fmt.Sprintf("u-guest%d", i), fmt.Sprintf("org-%d", i), fmt.Sprintf("inv-%d", i)
		w.user(owner, "user")
		w.user(guest, "user")
		w.org(org, owner, nil)
		w.invite(token, org, platformSender)
		req := selfRequest(baseTime)
		req.UserID, req.CancelHash = owner, accountdelete.HashToken("cancel-"+org)
		_, err := w.store.RequestDeletion(context.Background(), req)
		w.must(err)

		var acceptErr, cancelErr error
		atOnce(i, func() { _, cancelErr = w.store.CancelDeletion(context.Background(), req.CancelHash, time.Now()) },
			func() { acceptErr = w.accept(token, guest) })
		if cancelErr != nil || acceptErr != nil && !errors.Is(acceptErr, storage.ErrOrgTakesNoNewPeople) {
			t.Fatalf("round %d: cancel %v, accept %v", i, cancelErr, acceptErr)
		}
	}
	w.noDeadlocks()
}

// ownersWrite is one write of access the organization's owner makes while an invite is accepted.
type ownersWrite func(w *world, org, owner, other string) error

func handOver(w *world, org, owner, other string) error {
	_, err := w.store.TransferOwnership(uncheckedContext(), org, owner, other)
	return err
}

func changeRole(w *world, org, owner, other string) error {
	return w.pg.UpdateOrgMemberRole(uncheckedContext(), storage.MemberChange{OrgID: org, ActorID: owner, UserID: other}, "admin")
}

func removeOther(w *world, org, owner, other string) error {
	return w.pg.RemoveOrgMember(uncheckedContext(), storage.MemberChange{OrgID: org, ActorID: owner, UserID: other})
}

// Handing the organization over, and changing or removing the inviter.
func TestLockOrder_AnAcceptAndTheOwnersWritesBothGoThrough(t *testing.T) {
	for name, c := range map[string]struct {
		ownerSends bool
		write      ownersWrite
	}{
		"hand over, the owner's invite": {true, handOver},
		"hand over, another's invite":   {false, handOver},
		"change the inviter's role":     {false, changeRole},
		"remove the inviter":            {false, removeOther},
	} {
		t.Run(name, func(t *testing.T) { raceAcceptAndWrite(t, c.ownerSends, c.write) })
	}
}

func raceAcceptAndWrite(t *testing.T, ownerSends bool, write ownersWrite) {
	w := newWorld(t)
	for i := range lockRounds {
		owner, other, guest := fmt.Sprintf("u-own%d", i), fmt.Sprintf("u-other%d", i), fmt.Sprintf("u-guest%d", i)
		org, token := fmt.Sprintf("org-%d", i), fmt.Sprintf("inv-%d", i)
		for _, id := range []string{owner, other, guest} {
			w.user(id, "user")
		}
		w.org(org, owner, map[string]string{other: "owner"})
		sender := other
		if ownerSends {
			sender = owner
		}
		w.invite(token, org, sender)
		var writeErr, acceptErr error
		atOnce(i, func() { writeErr = write(w, org, owner, other) }, func() { acceptErr = w.accept(token, guest) })
		if writeErr != nil || acceptErr != nil && !errors.Is(acceptErr, storage.ErrInviteInvalid) {
			t.Fatalf("round %d: write %v, accept %v", i, writeErr, acceptErr)
		}
	}
	w.noDeadlocks()
}

// The owner opens an invite to their own organization as they ask to be deleted.
func TestLockOrder_TheOwnersOwnAcceptAndRequestBothGetAnAnswer(t *testing.T) {
	w := newWorld(t)
	w.servicePrincipal()
	for i := range lockRounds {
		owner, org, token := fmt.Sprintf("u-own%d", i), fmt.Sprintf("org-%d", i), fmt.Sprintf("inv-%d", i)
		w.user(owner, "user")
		w.org(org, owner, nil)
		w.invite(token, org, platformSender)
		req := selfRequest(baseTime)
		req.UserID, req.CancelHash = owner, accountdelete.HashToken("cancel-"+org)

		var requestErr, acceptErr error
		atOnce(i, func() { _, requestErr = w.store.RequestDeletion(context.Background(), req) },
			func() { acceptErr = w.accept(token, owner) })
		if requestErr != nil || !errors.Is(acceptErr, storage.ErrAlreadyOrgMember) {
			t.Fatalf("round %d: request %v, accept %v", i, requestErr, acceptErr)
		}
	}
	w.noDeadlocks()
}

// The day-20 purge of the owner: the accept is refused, or finds its invite already gone.
func TestLockOrder_AnAcceptNeverBlocksThePurge(t *testing.T) {
	w := newWorld(t)
	w.servicePrincipal()
	for i := range lockRounds {
		owner, guest, org, token := fmt.Sprintf("u-own%d", i), fmt.Sprintf("u-guest%d", i), fmt.Sprintf("org-%d", i), fmt.Sprintf("inv-%d", i)
		w.user(owner, "user")
		w.user(guest, "user")
		w.org(org, owner, nil)
		w.invite(token, org, platformSender)
		req := selfRequest(baseTime)
		req.UserID, req.CancelHash, req.DeleteNow, req.DueAt = owner, "", true, time.Now()
		_, err := w.store.RequestDeletion(context.Background(), req)
		w.must(err)

		var purgeErr, acceptErr error
		atOnce(i, func() { _, purgeErr = w.store.PurgeAccount(context.Background(), owner) },
			func() { acceptErr = w.accept(token, guest) })
		refused := errors.Is(acceptErr, storage.ErrOrgTakesNoNewPeople) || errors.Is(acceptErr, storage.ErrInviteInvalid)
		if purgeErr != nil || !refused {
			t.Fatalf("round %d: purge %v, accept %v", i, purgeErr, acceptErr)
		}
	}
	w.noDeadlocks()
}

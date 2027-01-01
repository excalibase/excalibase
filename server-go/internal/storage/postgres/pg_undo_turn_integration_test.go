//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	busyOrg     = "org-busy"
	busyWorkers = 8
	// undoLimit is within how long an undo is answered.
	undoLimit = 5 * time.Second
)

// busyAccount is mail-a with a changed address while it is in use.
type busyAccount struct {
	emailChangeProbe
	made     atomic.Int64
	refused  atomic.Int64
	failures chan error
	stop     context.CancelFunc
	idle     chan struct{}
}

func newBusyAccount(t *testing.T) *busyAccount {
	t.Helper()
	b := &busyAccount{emailChangeProbe: newEmailChangeProbe(t), failures: make(chan error, busyWorkers), idle: make(chan struct{})}
	seedOrgWithOwner(t, b.store, busyOrg, "mail-a")
	b.addMember(busyOrg, "mail-b", domain.OrgRoleDeveloper, "mail-b")
	b.moveAddress("mail-a")
	running, stop := context.WithCancel(context.Background())
	b.stop = stop
	signedIn, left := b.stamped("mail-a"), atomic.Int64{}
	left.Store(busyWorkers)
	for range busyWorkers {
		go func() {
			b.work(running, signedIn)
			if left.Add(-1) == 0 {
				close(b.idle)
			}
		}()
	}
	t.Cleanup(func() { stop(); <-b.idle })
	for deadline := time.Now().Add(10 * time.Second); b.made.Load() < 3*busyWorkers; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the account never became busy")
		}
	}
	return b
}

// work changes one member's role until it is stopped or the sign-in is refused.
func (b *busyAccount) work(running, signedIn context.Context) {
	roles := []string{domain.OrgRoleAdmin, domain.OrgRoleViewer}
	for i := 0; running.Err() == nil; i++ {
		err := b.store.UpdateOrgMemberRole(signedIn, storage.MemberChange{OrgID: busyOrg, ActorID: "mail-a", UserID: "mail-b"}, roles[i%2])
		switch {
		case err == nil:
			b.made.Add(1)
		case errors.Is(err, credgen.ErrStale):
			b.refused.Add(1)
			return
		default:
			b.failures <- err
			return
		}
	}
}

func (b *busyAccount) undone(what string, undo <-chan error) error {
	b.t.Helper()
	began := time.Now()
	select {
	case err := <-undo:
		b.t.Logf("%s answered after %s", what, time.Since(began).Round(time.Millisecond))
		return err
	case <-time.After(undoLimit):
		b.stop()
		b.t.Errorf("%s has no answer after %s", what, undoLimit)
		return <-undo
	}
}

func TestUndo_IsAnsweredWhileTheAccountIsInUse(t *testing.T) {
	b := newBusyAccount(t)
	if err := b.undone("the undo", b.startUndo()); err != nil {
		t.Fatal(err)
	}
	if got := b.email("mail-a"); got != "mail-a@example.test" {
		t.Errorf("the address is %s", got)
	}
	select {
	case <-b.idle:
	case <-time.After(undoLimit):
		t.Fatal("requests of the old sign-in still go on")
	}
	if b.refused.Load() != busyWorkers || len(b.failures) != 0 {
		t.Errorf("%d of %d requests were told to sign in again, %d failed", b.refused.Load(), busyWorkers, len(b.failures))
	}
}

func TestUndo_TwoClicksUndoOnce(t *testing.T) {
	b := newBusyAccount(t)
	one, two := b.startUndo(), b.startUndo()
	first, second := b.undone("the first click", one), b.undone("the second click", two)
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, storage.ErrStudioEmailChangeInvalid) {
		t.Errorf("%v and %v, want one undo and one link that is spent", first, second)
	}
}

// The server stops while the undo waits for its turn: nothing is half done, the account goes on, and the link still works.
func TestUndo_ThatIsCutOffWhileItWaitsCanBeClickedAgain(t *testing.T) {
	b := newEmailChangeProbe(t)
	b.moveAddress("mail-a")
	signedIn := b.stamped("mail-a")
	writer, err := b.store.db.Begin()
	b.must(err)
	defer writer.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	b.must(credgen.Hold(signedIn, writer, "mail-a"))

	cut := b.startUndo()
	waitForLockWaiters(t, b.store, 1)
	mustExec(t, b.store, `SELECT pg_terminate_backend(pid) FROM pg_locks WHERE NOT granted`)
	if err := <-cut; err == nil {
		t.Fatal("the undo was cut off and says it is done")
	}
	if got := b.email("mail-a"); got != "mail-a-moved@example.test" {
		t.Errorf("half an undo: the address is %s", got)
	}
	b.must(b.store.inTx(signedIn, func(tx *sql.Tx) error { return credgen.Hold(signedIn, tx, "mail-a") }))
	b.must(writer.Commit())
	if err := <-b.startUndo(); err != nil {
		t.Errorf("the second click: %v", err)
	}
}

// A deletion of the account holds its organizations and then the account. Whichever of the two holds the account
// first, both end, and the address is back.
func TestUndo_BesideADeletionThatHoldsTheAccount(t *testing.T) {
	for _, first := range []string{"the deletion", "a write before both"} {
		t.Run(first, func(t *testing.T) {
			p := newEmailChangeProbe(t)
			seedOrgWithOwner(t, p.store, busyOrg, "mail-a")
			p.moveAddress("mail-a")
			signedIn := p.stamped("mail-a")
			before, err := p.store.db.Begin()
			p.must(err)
			defer before.Rollback() //nolint:errcheck // rollback after a commit is a no-op
			p.must(credgen.Hold(signedIn, before, "mail-a"))
			if first == "the deletion" {
				p.must(before.Rollback())
			}
			deletion, err := p.store.db.Begin()
			p.must(err)
			defer deletion.Rollback() //nolint:errcheck // rollback after a commit is a no-op
			_, err = deletion.Exec(`SELECT 1 FROM orgs WHERE owner_id = 'mail-a' FOR UPDATE`)
			p.must(err)
			ended := make(chan error, 1)
			hold := func() {
				_, err := deletion.Exec(`UPDATE users SET updated_at = now() WHERE id = 'mail-a'`)
				ended <- err
			}
			var undo <-chan error
			if first == "the deletion" {
				hold()
				undo = p.startUndo()
				waitForLockWaiters(t, p.store, 1)
			} else {
				undo = p.startUndo()
				waitForLockWaiters(t, p.store, 1)
				go hold()
				waitForLockWaiters(t, p.store, 2)
				p.must(before.Commit())
			}
			p.must(<-ended)
			p.must(deletion.Commit())
			p.must(<-undo)
			if got := p.email("mail-a"); got != "mail-a@example.test" {
				t.Errorf("the address is %s", got)
			}
		})
	}
}

// One write holds the account; a confirm of the second step and then an undo wait behind it. Both end when it commits.
func TestAConfirmAndAnUndoBehindOneWriteBothEnd(t *testing.T) {
	for round := range 3 {
		p := newEmailChangeProbe(t)
		p.moveAddress("mail-a")
		in := p.stamped("mail-a")
		p.must(p.store.BeginStudioMFA(in, "mail-a"))
		w, err := p.store.db.Begin()
		p.must(err)
		defer w.Rollback()
		p.must(credgen.Hold(in, w, "mail-a"))
		confirm := make(chan error, 1)
		go func() { confirm <- p.store.ConfirmStudioMFA(in, "mail-a", 1, []string{"h"}, time.Now()) }()
		waitForLockWaiters(t, p.store, 1)
		undo := p.startUndo()
		waitForLockWaiters(t, p.store, 2)
		began := time.Now()
		p.must(w.Commit())
		cerr, uerr := <-confirm, <-undo
		t.Logf("round %d: confirm %v, undo %v, after %s", round, cerr, uerr, time.Since(began).Round(time.Millisecond))
		if uerr != nil || isTxConflict(cerr) || time.Since(began) > 900*time.Millisecond {
			t.Errorf("confirm %v, undo %v after %s", cerr, uerr, time.Since(began))
		}
	}
}

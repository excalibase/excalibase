//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1134: a suspension never takes away "delete now", a staff takeover keeps the customer's date, and a lift
// never leaves the holder without a working link.

// suspendedOnDay is a holder who asked that many days ago and was suspended during the wait.
func suspendedOnDay(t *testing.T, days int) *world {
	t.Helper()
	w := askedThenSuspended(t)
	w.askedDaysAgo(days)
	w.exec(`UPDATE account_deletions SET due_at = requested_at + interval '7 days'`)
	return w
}

func (w *world) deletedNow(key accountdelete.ExpediteKey) {
	w.t.Helper()
	done, err := w.store.ExpediteDeletion(context.Background(), key)
	if err != nil || done.UserID != alice || len(done.Projects) != 1 {
		w.t.Fatalf("delete now: %+v %v", done, err)
	}
	if err := w.claimTeardown(); err != nil {
		w.t.Fatalf("teardown after delete now: %v", err)
	}
	w.exec(`DELETE FROM database_instances WHERE project_id = 'prj-a'`)
	w.exec(`DELETE FROM projects WHERE org_id = $1`, orgSolo)
	if _, err := w.store.PurgeAccount(context.Background(), alice); err != nil {
		w.t.Fatalf("purge after delete now: %v", err)
	}
}

func TestHeld_ASuspendedHolderDeletesNowWithTheirLink(t *testing.T) {
	for name, days := range map[string]int{"inside the 7 days": 3, "after the date passed": 12} {
		t.Run(name, func(t *testing.T) {
			w := suspendedOnDay(t, days)
			hash := accountdelete.HashToken("cancel-token")
			if user, err := w.store.PendingAccount(context.Background(), hash); err != nil || user != alice {
				t.Fatalf("the link is dead: %q %v", user, err)
			}
			w.deletedNow(accountdelete.ExpediteKey{CancelHash: hash})
		})
		t.Run(name+", no password", func(t *testing.T) {
			w := suspendedOnDay(t, days)
			hash, confirm := accountdelete.HashToken("cancel-token"), accountdelete.HashToken("second")
			if _, err := w.store.SaveExpediteConfirm(context.Background(), hash, confirm, time.Now().Add(accountdelete.ConfirmWindow)); err != nil {
				t.Fatalf("second link: %v", err)
			}
			w.deletedNow(accountdelete.ExpediteKey{ConfirmHash: confirm})
		})
	}
}

// The link gives a suspended person nothing but delete now: cancel stays refused.
func TestHeld_ASuspendedHolderStillCannotCancel(t *testing.T) {
	w := suspendedOnDay(t, 3)
	if _, err := w.store.CancelDeletion(context.Background(), accountdelete.HashToken("cancel-token"), baseTime); !errors.Is(err, accountdelete.ErrSuspended) {
		t.Fatalf("got %v", err)
	}
}

func TestHeld_AStaffTakeoverOnDay19KeepsTheCustomersDateAndIsGoneOnDay20(t *testing.T) {
	w := suspendedOnDay(t, 19)
	revoked, err := w.store.RequestDeletion(context.Background(), staffRequest())
	if err != nil || !revoked.TakenOver {
		t.Fatalf("takeover: %+v %v", revoked, err)
	}
	if w.count(`SELECT count(*) FROM account_deletions WHERE requested_by = 'admin-1' AND customer_requested AND requested_at < now() - interval '18 days'`) != 1 {
		t.Fatal("the customer's request date or the record that they asked is gone")
	}
	if expired := w.expire(); len(expired) != 0 {
		t.Fatalf("expired %v on day 19", expired)
	}
	w.askedDaysAgo(20)
	if expired := w.expire(); len(expired) != 1 || expired[0] != alice {
		t.Fatalf("expired %v on day 20", expired)
	}
	if w.count(`SELECT count(*) FROM account_deletions WHERE delete_now AND due_at <= now() AND 'prj-a' = ANY(scheduled_projects)`) != 1 {
		t.Fatal("not a delete-now of its projects")
	}
}

func TestHeld_AStaffDeletionNobodyAskedForKeepsItsOwnRules(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	revoked, err := w.store.RequestDeletion(context.Background(), staffRequest())
	if err != nil || revoked.TakenOver {
		t.Fatalf("%+v %v", revoked, err)
	}
	w.askedDaysAgo(21)
	if expired := w.expire(); len(expired) != 0 {
		t.Fatalf("expired %v", expired)
	}
}

func TestHeld_TheOldLinkWorksUntilTheNewOneIsRecorded(t *testing.T) {
	w := suspendedOnDay(t, 8)
	w.lift()
	// The mail did not go out and even the renewed date has passed.
	w.exec(`UPDATE account_deletions SET due_at = now() - interval '1 minute'`)
	if owed := w.owed(); len(owed) != 1 {
		t.Fatalf("owed %v", owed)
	}
	if _, err := w.store.PurgeAccount(context.Background(), alice); !errors.Is(err, accountdelete.ErrNotDue) {
		t.Fatalf("purge while owed: %v", err)
	}
	if err := w.claimTeardown(); !errors.Is(err, storage.ErrProjectHeldByAccountDeletion) {
		t.Fatalf("teardown while owed: %v", err)
	}
	if _, err := w.store.CancelDeletion(context.Background(), accountdelete.HashToken("cancel-token"), baseTime); err != nil {
		t.Fatalf("cancel with the old link: %v", err)
	}
}

func TestHeld_TheNewLinkReplacesTheOldOne(t *testing.T) {
	w := suspendedOnDay(t, 8)
	w.lift()
	if recorded, err := w.store.RecordCancelLink(context.Background(), alice, accountdelete.HashToken("new-link"), time.Now().Add(accountdelete.GracePeriod)); err != nil || !recorded {
		t.Fatalf("record: %v %v", recorded, err)
	}
	if _, err := w.store.CancelDeletion(context.Background(), accountdelete.HashToken("cancel-token"), baseTime); !errors.Is(err, accountdelete.ErrTokenInvalid) {
		t.Fatalf("the old link: %v", err)
	}
}

// One account that cannot be read or written must not keep the others past day 20.
func TestHeld_OneFailingAccountDoesNotStopTheOthers(t *testing.T) {
	w := suspendedOnDay(t, 21)
	w.user(bob, "user")
	w.pendingAt(bob, false, "21 days")
	w.suspend(bob)
	w.exec(`CREATE FUNCTION refuse_alice() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	w.exec(`CREATE TRIGGER refuse_alice BEFORE UPDATE ON account_deletions FOR EACH ROW WHEN (OLD.user_id = 'u-alice') EXECUTE FUNCTION refuse_alice()`)
	expired, err := w.store.ExpireHolds(context.Background(), accountdelete.PersonalDataDeadline)
	if err == nil || !strings.Contains(err.Error(), alice) || len(expired) != 1 || expired[0] != bob {
		t.Fatalf("expired %v, err %v", expired, err)
	}
}

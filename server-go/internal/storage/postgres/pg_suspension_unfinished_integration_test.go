//go:build integration

package postgres

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The account's page tells work that still goes on from a row that only stays for late steps, by what the server
// that did the work wrote, an older one's included.
func TestTheAccountPageSaysWhetherASuspensionOrAReleaseIsUnfinished(t *testing.T) {
	console, store, ctx := unsettledFixture(t)
	says := func(when string, want bool) {
		t.Helper()
		for user, wanted := range map[string]bool{"u-cust": want, "u-other": false} {
			detail, err := console.ReadUserDetail(ctx, user)
			if err != nil || detail.Suspension.Unfinished != wanted {
				t.Errorf("%s, %s: unfinished %v, want %v (%v)", when, user, detail != nil && detail.Suspension.Unfinished, wanted, err)
			}
		}
	}
	must := func(err error) { t.Helper(); stepWorked(t, err) }
	// pass is one pass: it takes the row, and ends as the finisher does.
	pass := func(kind string, end func(owner string, now time.Time) error) {
		t.Helper()
		now := time.Now().Add(time.Hour)
		rows, err := store.due.ClaimDueWork(ctx, "pass", now, time.Minute, 5, []string{kind})
		if err != nil || len(rows) != 1 {
			t.Fatalf("claim %s: %v %v", kind, rows, err)
		}
		says("a pass under way, "+kind, true)
		must(end("pass", time.Now()))
	}
	fails := func(kind string) func(string, time.Time) error {
		return func(owner string, now time.Time) error {
			_, err := store.due.FailDueWork(ctx, kind, "u-cust", owner, now.Add(time.Hour), now, "a port is still open")
			return err
		}
	}
	ends := func(kind string) func(string, time.Time) error {
		return func(owner string, now time.Time) error {
			done, again, err := console.FinishWork(ctx, kind, "u-cust", owner)
			if err != nil || done {
				t.Fatalf("finish %s: done %v, %v; the row has to stay", kind, done, err)
			}
			_, err = store.due.CompleteDueWork(ctx, kind, "u-cust", owner, again, now)
			return err
		}
	}

	says("before", false)
	must(console.Suspend(ctx, unsettledSuspension, nil))
	says("suspended just now", true)
	pass(storage.DueAccountClose, fails(storage.DueAccountClose))
	says("the closing failed once", true)
	pass(storage.DueAccountClose, ends(storage.DueAccountClose))
	says("closed, the row stays", false)
	must(console.Suspend(ctx, unsettledSuspension, []adminconsole.SuspendedApp{{ProjectID: "p-cust", AppID: "a-run", AppName: "a-run"}}))
	says("suspended again", true)

	must(console.Unsuspend(ctx, "u-cust"))
	says("released just now", true)
	pass(storage.DueAccountOpen, fails(storage.DueAccountOpen))
	says("the opening failed once", true)
	// An app rests longer than the row has to stay, so the row is due after keep_until.
	rest := func(until string) {
		_, err := console.db.ExecContext(ctx, `UPDATE abuse_suspension_apps SET start_after = $1::timestamptz WHERE user_id = 'u-cust'`, until)
		must(err)
	}
	rest(time.Now().Add(30 * time.Minute).Format(time.RFC3339Nano))
	pass(storage.DueAccountOpen, func(owner string, now time.Time) error {
		_, err := store.due.CompleteDueWork(ctx, storage.DueAccountOpen, "u-cust", owner, now.Add(30*time.Minute), now)
		return err
	})
	says("an app waits for its next start", true)
	rest("infinity")
	pass(storage.DueAccountOpen, ends(storage.DueAccountOpen))
	says("the app is given up, the row stays", false)
	_, err := console.db.ExecContext(ctx, `DELETE FROM due_work`)
	must(err)
	says("the row is gone", false)
}

func stepWorked(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Twenty minutes after a release two starts of an app came to nothing and the third is due, but no server has taken the
// row yet: the app is still down, so the page, which stops asking at the first "finished", may not say so.
func TestTheAccountPageStaysUnfinishedWhileAnAppsNextStartIsDueButNotTaken(t *testing.T) {
	console, _, ctx := unsettledFixture(t)
	says := func(when string, want bool) {
		t.Helper()
		detail, err := console.ReadUserDetail(ctx, "u-cust")
		stepWorked(t, err)
		if detail.Suspension.Unfinished != want {
			t.Errorf("%s: unfinished %v, want %v", when, !want, want)
		}
	}
	at := func(due string) {
		t.Helper()
		_, err := console.db.ExecContext(ctx, `UPDATE due_work SET keep_until = clock_timestamp() - interval '10 minutes', due_at = clock_timestamp() + $1::interval WHERE project_id = 'u-cust'`, due)
		stepWorked(t, err)
		_, err = console.db.ExecContext(ctx, `UPDATE abuse_suspension_apps SET failed_starts = 2, start_after = clock_timestamp() + $1::interval WHERE user_id = 'u-cust'`, due)
		stepWorked(t, err)
	}
	stepWorked(t, console.Suspend(ctx, unsettledSuspension, []adminconsole.SuspendedApp{{ProjectID: "p-cust", AppID: "a-run", AppName: "a-run"}}))
	stepWorked(t, console.Unsuspend(ctx, "u-cust"))
	at("10 minutes")
	says("the app rests before its next start", true)
	at("-1 second")
	owed, err := console.OwesStart(ctx, "p-cust", "a-run")
	if err != nil || !owed {
		t.Fatalf("the start is owed: %v, %v", owed, err)
	}
	says("its next start is due and not taken", true)
	stepWorked(t, console.ForgetSuspendedApp(ctx, "u-cust", "p-cust", "a-run"))
	says("the app runs", false)
}

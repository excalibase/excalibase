//go:build integration

package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Suspend and release clicked at the same moment: the account is left with the row its standing asks for.
func TestASuspendAndAReleaseClickedTogetherNoteTheStandingThatWon(t *testing.T) {
	console, _, ctx := unsettledFixture(t)
	for round := range 200 {
		done := make(chan error, 2)
		go func() { done <- console.Suspend(ctx, unsettledSuspension, nil) }()
		go func() { done <- console.Unsuspend(ctx, "u-cust") }()
		if err := errors.Join(<-done, <-done); err != nil {
			t.Fatal(err)
		}
		user, err := console.FindUser(ctx, "u-cust")
		if err != nil {
			t.Fatal(err)
		}
		want := storage.DueAccountOpen
		if user.Suspended {
			want = storage.DueAccountClose
		}
		if got := noted(t, console); !slices.Equal(got, []string{want}) {
			t.Fatalf("round %d: suspended %v, noted %v", round, user.Suspended, got)
		}
	}
}

// Another transaction holds the account: a click ends with its request and leaves nothing half written, and the same
// click works once the account is free.
func TestAClickOnAHeldAccountEndsWithItsRequestAndWritesNothing(t *testing.T) {
	console, _, ctx := unsettledFixture(t)
	held, err := console.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback() }()
	if _, err := held.Exec(`SELECT 1 FROM users WHERE id = 'u-cust' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := console.Suspend(short, unsettledSuspension, twoApps); err == nil {
		t.Fatal("a click on a held account reports success")
	}
	if err := held.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := noted(t, console); len(got) != 0 || len(listedApps(t, console)) != 0 {
		t.Fatalf("half written: %v %v", got, listedApps(t, console))
	}
	if err := console.Suspend(ctx, unsettledSuspension, twoApps); err != nil {
		t.Fatal(err)
	}
	if got := noted(t, console); !slices.Equal(got, []string{storage.DueAccountClose}) {
		t.Fatalf("noted = %v", got)
	}
}

// The server's connection dies inside the click, after the suspension was written and before it was committed.
func TestAClickThatDiesHalfWayLeavesNothing(t *testing.T) {
	console, _, ctx := unsettledFixture(t)
	if _, err := console.db.Exec(`CREATE FUNCTION dies() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_terminate_backend(pg_backend_pid()); RETURN NEW; END $$;
		CREATE TRIGGER dies BEFORE INSERT ON due_work FOR EACH ROW EXECUTE FUNCTION dies()`); err != nil {
		t.Fatal(err)
	}
	if err := console.Suspend(ctx, unsettledSuspension, twoApps); err == nil {
		t.Fatal("a click that died reports success")
	}
	user, err := console.FindUser(ctx, "u-cust")
	if err != nil {
		t.Fatal(err)
	}
	if user.Suspended || !user.Active || len(noted(t, console)) != 0 || len(listedApps(t, console)) != 0 {
		t.Fatalf("half written: %+v %v %v", user, noted(t, console), listedApps(t, console))
	}
}

func TestASuspensionOfNobodyNotesNothing(t *testing.T) {
	console, _, ctx := unsettledFixture(t)
	nobody := unsettledSuspension
	nobody.UserID = "u-nobody"
	if err := console.Suspend(ctx, nobody, nil); !errors.Is(err, adminconsole.ErrUserNotFound) {
		t.Fatalf("err = %v", err)
	}
	if got := noted(t, console); len(got) != 0 {
		t.Fatalf("noted = %v", got)
	}
}

// A row made for the other standing is handed over to the work the account asks for now, in both directions.
func TestHandOverNotesWhatTheStandingAsksFor(t *testing.T) {
	console, store, ctx := unsettledFixture(t)
	for _, step := range []struct {
		click func() error
		want  string
	}{
		{func() error { return console.Suspend(ctx, unsettledSuspension, nil) }, storage.DueAccountClose},
		{func() error { return console.Unsuspend(ctx, "u-cust") }, storage.DueAccountOpen},
	} {
		if err := step.click(); err != nil {
			t.Fatal(err)
		}
		if _, err := console.db.Exec(`DELETE FROM due_work`); err != nil {
			t.Fatal(err)
		}
		if err := store.HandOver(ctx, "u-cust"); err != nil {
			t.Fatal(err)
		}
		if got := noted(t, console); !slices.Equal(got, []string{step.want}) {
			t.Errorf("noted = %v, want %s", got, step.want)
		}
	}
}

// A start is owed only while a release is at work on the app: not on a suspended account, not after the app was given
// up, and not for a row that a release without a note left behind.
func TestAStartIsOwedOnlyWhileAReleaseWorksOnTheApp(t *testing.T) {
	console, store, ctx := unsettledFixture(t)
	owed := func(when string, want bool) {
		t.Helper()
		got, err := store.OwesStart(ctx, "p-cust", "a-run")
		if err != nil || got != want {
			t.Errorf("%s: owed %v %v, want %v", when, got, err, want)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	owed("never suspended", false)
	must(console.Suspend(ctx, unsettledSuspension, twoApps))
	owed("suspended", false)
	must(console.Unsuspend(ctx, "u-cust"))
	owed("released", true)
	for range 3 {
		_, err := store.CountFailedStart(ctx, "u-cust", "p-cust", "a-run", true)
		must(err)
	}
	owed("given up", false)
	must(console.Unsuspend(ctx, "u-cust"))
	owed("clicked again", true)
	_, err := console.db.Exec(`DELETE FROM due_work`)
	must(err)
	owed("a row left behind", false)
}

// A release that reports an app as started, after the account was suspended again, must not drop it: the next release needs it.
func TestAnAppIsNotForgottenOnAnAccountSuspendedAgain(t *testing.T) {
	console, store, ctx := unsettledFixture(t)
	for _, step := range []struct {
		click func() error
		left  int
	}{
		{func() error { return console.Suspend(ctx, unsettledSuspension, twoApps) }, 1},
		{func() error { return console.Unsuspend(ctx, "u-cust") }, 0},
	} {
		if err := step.click(); err != nil {
			t.Fatal(err)
		}
		store.quietOver(t, 9) // a released app is forgotten once no stop can still be on its way
		if err := console.ForgetSuspendedApp(ctx, "u-cust", "p-cust", "a-run"); err != nil {
			t.Fatal(err)
		}
		if got := listedApps(t, console); len(got) != step.left {
			t.Errorf("apps left = %v, want %d", got, step.left)
		}
	}
}

// A second click while a server holds the account's row: the row stays under its holder, is run again and stays long
// enough for the new click, and the run begun before that click cannot end it.
func TestAClickDuringARunIsNotLost(t *testing.T) {
	console, store, ctx := unsettledFixture(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(console.Suspend(ctx, unsettledSuspension, nil))
	kinds := []string{storage.DueAccountClose, storage.DueAccountOpen}
	if rows, err := store.due.ClaimDueWork(ctx, "one", time.Now().Add(3*time.Minute), time.Hour, 5, kinds); err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	store.quietOver(t, 9)
	must(console.Unsuspend(ctx, "u-cust"))
	if got := noted(t, console); len(got) != 2 {
		t.Errorf("the held row went away under its holder: %v", got)
	}
	must(console.Suspend(ctx, unsettledSuspension, nil))
	var again, stays bool
	must(console.db.QueryRow(`SELECT wake_due IS NOT NULL, keep_until > clock_timestamp() + interval '4 minutes' FROM due_work WHERE kind = 'account_close'`).Scan(&again, &stays))
	if !again || !stays {
		t.Errorf("the new click: runs again %v, stays long enough %v", again, stays)
	}
	store.quietOver(t, 9)
	if done, _, err := console.FinishWork(ctx, storage.DueAccountClose, "u-cust", "one"); err != nil || done {
		t.Errorf("the run begun before the click ended it: %v %v", done, err)
	}
}

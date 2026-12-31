//go:build integration

package postgres

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var twoApps = []adminconsole.SuspendedApp{{ProjectID: "p-cust", AppID: "a-run", AppName: "a-run"}}

func failedStarts(t *testing.T, console *AdminConsole) int {
	t.Helper()
	var n int
	if err := console.db.QueryRow(`SELECT COALESCE(max(failed_starts), -1) FROM abuse_suspension_apps WHERE app_id = 'a-run'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func countRefusedStart(t *testing.T, store unsettledStore) {
	if _, err := store.CountFailedStart(context.Background(), "u-cust", "p-cust", "a-run", true); err != nil {
		t.Error(err)
	}
}

// Tries are counted once each also when two servers count together, not on a suspended account, and a new suspension
// starts over. An app given up is owed nothing by the pass and stays on the list for the next click on release.
func TestFailedStartsAreCountedOnTheReleasedAccountOnly(t *testing.T) {
	console, store, ctx := unsettledFixture(t)
	count := func() { countRefusedStart(t, store) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(console.Suspend(ctx, unsettledSuspension, twoApps))
	count()
	if got := failedStarts(t, console); got != 0 {
		t.Errorf("counted %d on a suspended account", got)
	}
	must(console.Unsuspend(ctx, "u-cust"))
	var both sync.WaitGroup
	for range 2 {
		both.Go(count)
	}
	both.Wait()
	if got := failedStarts(t, console); got != 2 || len(listedApps(t, console)) != 1 {
		t.Errorf("two tries counted %d, still owed %v", got, listedApps(t, console))
	}
	apps, err := console.SuspendedApps(ctx, "u-cust")
	must(err)
	if rest := apps[0].Rest; rest < 4*time.Minute || rest > 6*time.Minute {
		t.Errorf("the next try is due in %s", rest)
	}
	count()
	if apps := listedApps(t, console); len(apps) != 0 {
		t.Errorf("after three refusals still owed: %v", apps)
	}
	store.quietOver(t, 9)
	store.settle(t, storage.DueAccountOpen)
	if len(noted(t, console)) != 0 {
		t.Fatal("the release should be done")
	}
	must(console.Unsuspend(ctx, "u-cust"))
	if apps, err := console.SuspendedApps(ctx, "u-cust"); err != nil || len(apps) != 1 || apps[0].Rest != 0 || failedStarts(t, console) != 0 {
		t.Errorf("staff's next click on release: %v %v, want the app owed at once", apps, err)
	}
	must(console.Suspend(ctx, unsettledSuspension, twoApps))
	must(console.Unsuspend(ctx, "u-cust"))
	if got := failedStarts(t, console); got != 0 || len(listedApps(t, console)) != 1 {
		t.Errorf("after a new suspension: %d tries, owed %v", got, listedApps(t, console))
	}
}

// With no room a try cannot be counted: it is made again, and nothing else is lost.
func TestAFullDiskCountsNoTry(t *testing.T) {
	console, store, ctx := unsettledFixture(t)
	if err := console.Suspend(ctx, unsettledSuspension, twoApps); err != nil {
		t.Fatal(err)
	}
	if err := console.Unsuspend(ctx, "u-cust"); err != nil {
		t.Fatal(err)
	}
	if _, err := console.db.Exec(`CREATE FUNCTION disk_full() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'could not extend file' USING ERRCODE = 'disk_full'; END $$;
		CREATE TRIGGER full_disk BEFORE UPDATE ON abuse_suspension_apps FOR EACH ROW EXECUTE FUNCTION disk_full()`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CountFailedStart(ctx, "u-cust", "p-cust", "a-run", false); err == nil {
		t.Error("a full disk is not reported")
	}
	if failedStarts(t, console) != 0 || len(listedApps(t, console)) != 1 {
		t.Errorf("%d tries, owed %v", failedStarts(t, console), listedApps(t, console))
	}
}

// An opening is noted only on a suspended account, a stop only on a released one.
func TestALateStepIsNotedForTheStandingItMissed(t *testing.T) {
	console, store, ctx := unsettledFixture(t)
	end := func(kind string) {
		t.Helper()
		store.quietOver(t, 9)
		store.settle(t, kind)
		if got := noted(t, console); len(got) != 0 {
			t.Fatalf("left: %v", got)
		}
	}
	for _, step := range []struct {
		click  func() error
		kind   string
		misses func() error
		fits   func() error
	}{
		{func() error { return console.Suspend(ctx, unsettledSuspension, nil) }, storage.DueAccountClose,
			func() error { return store.NoteOpening(ctx, "u-cust") }, func() error { return store.NoteStop(ctx, "u-cust") }},
		{func() error { return console.Unsuspend(ctx, "u-cust") }, storage.DueAccountOpen,
			func() error { return store.NoteStop(ctx, "u-cust") }, func() error { return store.NoteOpening(ctx, "u-cust") }},
	} {
		if err := step.click(); err != nil {
			t.Fatal(err)
		}
		end(step.kind)
		if err := step.fits(); err != nil || len(noted(t, console)) != 0 {
			t.Errorf("%s: a step that fits the standing is noted: %v %v", step.kind, noted(t, console), err)
		}
		if err := step.misses(); err != nil {
			t.Fatal(err)
		}
		if got := noted(t, console); len(got) != 1 || got[0] != step.kind {
			t.Errorf("%s: a late step leaves %v", step.kind, got)
		}
		end(step.kind)
	}
}

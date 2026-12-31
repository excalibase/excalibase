//go:build integration

package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// unsettledStore reads and ends the account rows of due_work as the pass does.
type unsettledStore struct {
	*AdminConsole
	due *Store
}

// settle makes every account row due, claims the kind as one server and ends it.
func (s unsettledStore) settle(t *testing.T, kind string) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE due_work SET due_at = clock_timestamp() - interval '1 second' WHERE kind LIKE 'account_%'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.due.ClaimDueWork(ctx, "one", time.Now().Add(time.Second), time.Minute, 5, []string{kind}); err != nil {
		t.Fatal(err)
	}
	done, _, err := s.FinishWork(ctx, kind, "u-cust", "one")
	if err != nil {
		t.Fatal(err)
	}
	if !done {
		if _, err := s.due.ReleaseDueWork(ctx, kind, "u-cust", "one"); err != nil {
			t.Fatal(err)
		}
	}
}

// quietOver lets the time pass in which a stop can still land.
func (s unsettledStore) quietOver(t *testing.T, minutes int) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE due_work SET keep_until = CASE WHEN keep_until IS NOT NULL THEN clock_timestamp() + make_interval(mins => 8 - $1) END WHERE kind LIKE 'account_%'`, minutes); err != nil {
		t.Fatal(err)
	}
}

func unsettledFixture(t *testing.T) (*AdminConsole, unsettledStore, context.Context) {
	t.Helper()
	store, console := consoleFixture(t)
	return console, unsettledStore{console, store}, context.Background()
}

var unsettledSuspension = adminconsole.Suspension{UserID: "u-cust", Email: "cust@mailinator.test", Reason: "abuse", Code: adminconsole.ReasonOther, At: time.Now()}

// noted lists the account rows by kind.
func noted(t *testing.T, console *AdminConsole) []string {
	t.Helper()
	var kinds string
	if err := console.db.QueryRow(`SELECT COALESCE(string_agg(kind, ',' ORDER BY kind), '') FROM due_work WHERE kind LIKE 'account_%'`).Scan(&kinds); err != nil {
		t.Fatal(err)
	}
	if kinds == "" {
		return []string{}
	}
	return strings.Split(kinds, ",")
}

func listedApps(t *testing.T, console *AdminConsole) []string {
	t.Helper()
	apps, err := console.SuspendedApps(context.Background(), "u-cust")
	if err != nil {
		t.Fatalf("suspended apps: %v", err)
	}
	ids := []string{}
	for _, app := range apps {
		ids = append(ids, app.AppID)
	}
	return ids
}

func TestSuspensionAndReleaseStayNotedUntilFinished(t *testing.T) {
	console, store, ctx := unsettledFixture(t)
	if err := console.Suspend(ctx, unsettledSuspension, nil); err != nil {
		t.Fatal(err)
	}
	if got := noted(t, console); !slices.Equal(got, []string{storage.DueAccountClose}) {
		t.Fatalf("after suspend noted = %v", got)
	}
	store.settle(t, storage.DueAccountClose)
	if got := noted(t, console); len(got) != 1 {
		t.Fatalf("forgotten while an opening can still land: %v", got)
	}
	store.quietOver(t, 9)
	store.settle(t, storage.DueAccountClose)
	if got := noted(t, console); len(got) != 0 {
		t.Fatalf("after it is finished noted = %v", got)
	}
}

// The pass ends a finished release while staff suspends the account again, both started at once with nothing forcing
// their order. The new suspension keeps its row and its list of apps.
func TestAFinishedReleaseAndANewSuspensionStartedTogether(t *testing.T) {
	console, store, ctx := unsettledFixture(t)
	running := []adminconsole.SuspendedApp{{ProjectID: "p-cust", AppID: "a-run", AppName: "a-run"}}
	lost := map[string]int{}
	for range 1500 {
		if err := console.Unsuspend(ctx, "u-cust"); err != nil {
			t.Fatal(err)
		}
		store.quietOver(t, 9)
		if _, err := console.db.Exec(`UPDATE due_work SET due_at = clock_timestamp() - interval '1 second', lease_owner = NULL, lease_expires_at = NULL, wake_due = NULL WHERE kind = 'account_open'`); err != nil {
			t.Fatal(err)
		}
		if rows, err := store.due.ClaimDueWork(ctx, "one", time.Now().Add(time.Second), time.Minute, 5, []string{storage.DueAccountOpen}); err != nil || len(rows) != 1 {
			t.Fatalf("claimed %v, %v", rows, err)
		}
		done := make(chan error, 2)
		go func() { _, _, err := console.FinishWork(ctx, storage.DueAccountOpen, "u-cust", "one"); done <- err }()
		go func() {
			done <- errors.Join(console.Suspend(ctx, unsettledSuspension, nil), console.RecordSuspendedApps(ctx, "u-cust", running))
		}()
		if err := errors.Join(<-done, <-done); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(noted(t, console), storage.DueAccountClose) {
			lost["row"]++
		}
		if len(listedApps(t, console)) != 1 {
			lost["apps"]++
		}
	}
	if len(lost) != 0 {
		t.Errorf("lost in 1500 rounds: %v", lost)
	}
}

// A row whose server went away is taken over, and the old holder can end nothing any more.
func TestADeadServersRowIsTakenOverAndTheOldHolderEndsNothing(t *testing.T) {
	console, store, ctx := unsettledFixture(t)
	if err := console.Suspend(ctx, unsettledSuspension, nil); err != nil {
		t.Fatal(err)
	}
	claim := func(owner string, at time.Time) int {
		rows, err := store.due.ClaimDueWork(ctx, owner, at, time.Minute, 5, []string{storage.DueAccountClose})
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	store.quietOver(t, 9)
	later := time.Now().Add(3 * time.Minute)
	if claim("dead", later) != 1 || claim("next", later.Add(30*time.Second)) != 0 || claim("next", later.Add(2*time.Minute)) != 1 {
		t.Fatal("a held row is taken, or a left one is not")
	}
	if done, _, err := console.FinishWork(ctx, storage.DueAccountClose, "u-cust", "dead"); err != nil || done {
		t.Errorf("the old holder ended the row: %v %v", done, err)
	}
	if done, _, err := console.FinishWork(ctx, storage.DueAccountClose, "u-cust", "next"); err != nil || !done {
		t.Errorf("the new holder could not: %v %v", done, err)
	}
}

// The disk of the platform database is full when the row is written: the click fails whole, and works once there is room.
func TestAFullDiskLeavesNoHalfSuspensionAndNoHalfRelease(t *testing.T) {
	console, _, ctx := unsettledFixture(t)
	must := func(q string) {
		t.Helper()
		if _, err := console.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	must(`CREATE FUNCTION disk_full() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'could not extend file' USING ERRCODE = 'disk_full'; END $$`)
	full, room := `CREATE TRIGGER full_disk BEFORE INSERT OR DELETE ON due_work FOR EACH ROW EXECUTE FUNCTION disk_full()`, `DROP TRIGGER full_disk ON due_work`
	standing := func() bool {
		t.Helper()
		user, err := console.FindUser(ctx, "u-cust")
		if err != nil {
			t.Fatal(err)
		}
		return user.Suspended || !user.Active
	}
	must(full)
	if err := console.Suspend(ctx, unsettledSuspension, nil); err == nil || standing() {
		t.Errorf("suspend on a full disk: err %v, suspended or inactive %v", err, standing())
	}
	must(room)
	if err := console.Suspend(ctx, unsettledSuspension, nil); err != nil {
		t.Fatal(err)
	}
	must(full)
	if err := console.Unsuspend(ctx, "u-cust"); err == nil || !standing() {
		t.Errorf("release on a full disk: err %v, still suspended %v", err, standing())
	}
	must(room)
}

// The older server claims with its own kinds, or with none named, beside the new rows.
func TestTheOlderServersFunctionsAndBackupsRunBesideAccountRows(t *testing.T) {
	console, store, ctx := unsettledFixture(t)
	if err := console.Suspend(ctx, unsettledSuspension, nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := store.due.NotifyDueWork(ctx, storage.DueBackup, "p-cust", now, now); err != nil {
		t.Fatal(err)
	}
	rows, err := store.due.ClaimDueWork(ctx, "older", now.Add(time.Hour), time.Minute, 9, []string{storage.DueFunctionTasks, storage.DueFunctionCron, storage.DueBackup})
	if err != nil || len(rows) != 1 || rows[0].Kind != storage.DueBackup {
		t.Fatalf("the older server claimed %v, %v", rows, err)
	}
	if removed, err := store.due.RemoveDueWork(ctx, storage.DueBackup, "p-cust", "older"); err != nil || !removed {
		t.Errorf("its row was not removed: %v %v", removed, err)
	}
}

// A started app leaves the list once no stop can still be on its way, although the release is not finished.
func TestAStartedAppLeavesTheListAfterTheQuietTime(t *testing.T) {
	console, _, ctx := unsettledFixture(t)
	running := []adminconsole.SuspendedApp{{ProjectID: "p-cust", AppID: "a-run", AppName: "a-run"}}
	if err := console.Suspend(ctx, unsettledSuspension, running); err != nil {
		t.Fatal(err)
	}
	if err := console.Unsuspend(ctx, "u-cust"); err != nil {
		t.Fatal(err)
	}
	if _, err := console.db.ExecContext(ctx, `UPDATE apps SET status = 'PAUSED' WHERE id = 'a-run'`); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ minutes, want int }{{1, 1}, {9, 0}} {
		minutes, want := step.minutes, step.want
		if _, err := console.db.ExecContext(ctx, `UPDATE due_work SET keep_until = clock_timestamp() + make_interval(mins => 8 - $1) WHERE kind = 'account_open'`, minutes); err != nil {
			t.Fatal(err)
		}
		if err := console.ForgetSuspendedApp(ctx, "u-cust", "p-cust", "a-run"); err != nil {
			t.Fatal(err)
		}
		if got := listedApps(t, console); len(got) != want {
			t.Errorf("%d minutes after the release: listed %v, want %d", minutes, got, want)
		}
		if err := console.RecordSuspendedApps(ctx, "u-cust", running); err != nil {
			t.Fatal(err)
		}
	}
}

// The migration keeps the apps of an account suspended before it, and that account's release is noted.
func TestTheSuspensionNoteMigrationOverAnAccountSuspendedBefore(t *testing.T) {
	ownServer(t)
	store, console := consoleFixture(t)
	ctx := context.Background()
	must := func(q string) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := store.migrateTo(222); err != nil {
		t.Fatal(err)
	}
	must(`UPDATE users SET active = false WHERE id = 'u-cust'`)
	must(`INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ('u-cust', 'c@x', 'before')`)
	must(`UPDATE apps SET status = 'PAUSED' WHERE id = 'a-run'`)
	must(`INSERT INTO abuse_suspension_apps (user_id, project_id, app_id, app_name, previous_replicas, container_id)
		SELECT 'u-cust', 'p-cust', a.id, a.id, 1, a.container_id FROM apps a WHERE a.id = 'a-run'`)
	if err := store.migrateTo(223); err != nil {
		t.Fatal(err)
	}
	if got := listedApps(t, console); len(got) != 1 {
		t.Fatalf("apps kept over the migration: %v", got)
	}
	if err := console.Unsuspend(ctx, "u-cust"); err != nil {
		t.Fatal(err)
	}
	if got := noted(t, console); !slices.Equal(got, []string{storage.DueAccountOpen}) {
		t.Errorf("the release of an account suspended before is not noted: %v", got)
	}
	if err := store.migrateTo(222); err != nil {
		t.Fatal(err)
	}
	if err := store.migrateToLatest(); err != nil {
		t.Fatal(err)
	}
}

func TestAReleaseIsForgottenOnlyAfterItsQuietTime(t *testing.T) {
	console, store, ctx := unsettledFixture(t)
	running := []adminconsole.SuspendedApp{{ProjectID: "p-cust", AppID: "a-run", AppName: "a-run"}}
	if err := console.Suspend(ctx, unsettledSuspension, running); err != nil {
		t.Fatal(err)
	}
	if err := console.Unsuspend(ctx, "u-cust"); err != nil {
		t.Fatal(err)
	}
	if err := console.ForgetSuspendedApp(ctx, "u-cust", "p-cust", "a-run"); err != nil {
		t.Fatal(err)
	}
	if got := listedApps(t, console); !slices.Equal(got, []string{"a-run"}) {
		t.Errorf("an app of an unsettled release is forgotten: %v", got)
	}
	store.settle(t, storage.DueAccountClose) // the suspension's own row, ended by its own lane
	store.settle(t, storage.DueAccountOpen)
	if got := noted(t, console); !slices.Equal(got, []string{storage.DueAccountOpen}) {
		t.Fatalf("a release was forgotten too early: %v", got)
	}
	store.quietOver(t, 9)
	store.settle(t, storage.DueAccountOpen)
	if got, apps := noted(t, console), listedApps(t, console); len(got) != 0 || len(apps) != 0 {
		t.Errorf("after the release is finished: noted %v, apps %v", got, apps)
	}
	// A stop that lands later notes the account again.
	if err := store.NoteStop(ctx, "u-cust"); err != nil {
		t.Fatal(err)
	}
	if got := noted(t, console); !slices.Equal(got, []string{storage.DueAccountOpen}) {
		t.Errorf("a late stop is not noted: %v", got)
	}
}

// A start takes the stopper's name away in the database, so also a server that does not know the name does it; an edit
// or a pause keeps it. The way back takes all names away, the way forward brings the rule again.
func TestAStartByAnyServerTakesTheNameAway(t *testing.T) {
	ownServer(t)
	store, _ := consoleFixture(t)
	name := func(statement string) (by string) {
		t.Helper()
		if _, err := store.db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		if err := store.db.QueryRow(`SELECT COALESCE(doc->>'stoppedBy', '') FROM apps WHERE id = 'a-run'`).Scan(&by); err != nil {
			t.Fatal(err)
		}
		return by
	}
	const stop, start = `UPDATE apps SET status = 'PAUSED', doc = doc || '{"status": "PAUSED", "stoppedBy": "owner"}' WHERE id = 'a-run'`,
		`UPDATE apps SET status = 'RESUMING', doc = jsonb_set(doc, '{status}', '"RESUMING"') WHERE id = 'a-run'`
	for step, c := range []struct{ do, want string }{
		{stop, "owner"}, {`UPDATE apps SET doc = doc || '{"port": 9090}' WHERE id = 'a-run'`, "owner"},
		{`UPDATE apps SET status = 'PAUSED' WHERE id = 'a-run'`, "owner"}, {start, ""}, {stop, "owner"},
	} {
		if by := name(c.do); by != c.want {
			t.Errorf("step %d: %q, want %q", step, by, c.want)
		}
	}
	if err := store.migrateTo(222); err != nil {
		t.Fatal(err)
	}
	if by := name(`SELECT 1`); by != "" {
		t.Errorf("after the way back: %q", by)
	}
	if err := store.migrateToLatest(); err != nil {
		t.Fatal(err)
	}
	if name(stop); name(start) != "" {
		t.Error("the rule is not back")
	}
}

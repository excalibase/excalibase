//go:build integration

package handler

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// The pass that finishes a suspension or release, on a real database with the real app service.

func newFinishFixture(t *testing.T) *releaseFixture {
	f := newReleaseFixture(t)
	return f
}

// pass makes every note look untouched for that long, runs the pass and lets it end.
func (f *releaseFixture) pass(minutes int) {
	f.t.Helper()
	if _, err := f.store.DB().Exec(`UPDATE due_work SET due_at = clock_timestamp() - interval '1 second', keep_until = CASE WHEN keep_until IS NOT NULL THEN clock_timestamp() + make_interval(mins => 8 - $1) END WHERE kind LIKE 'account_%' AND lease_owner IS NULL`, minutes); err != nil {
		f.t.Fatal(err)
	}
	f.runPass(f.suspensions)
}

// runPass starts what is due on that server and waits until no account row is held.
func (f *releaseFixture) runPass(on *adminconsole.SuspensionService) {
	f.t.Helper()
	on.FinishUnsettled(context.Background())
	f.waitIdle()
}

func (f *releaseFixture) waitIdle() {
	f.t.Helper()
	f.waitFor("the pass to end", func() bool {
		var held int
		err := f.store.DB().QueryRow(`SELECT count(*) FROM due_work WHERE kind LIKE 'account_%' AND lease_owner IS NOT NULL`).Scan(&held)
		return err == nil && held == 0
	})
}

// owedAfterTheQuietTime counts the apps a release still has to start once a pass may forget the started ones.
func (f *releaseFixture) owedAfterTheQuietTime() int {
	f.t.Helper()
	f.pass(9)
	return f.recordedToRestart()
}

func (f *releaseFixture) noted() int {
	f.t.Helper()
	var n int
	if err := f.store.DB().QueryRow(`SELECT COUNT(DISTINCT project_id) FROM due_work WHERE kind LIKE 'account_%'`).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *releaseFixture) deleteProject() {
	f.t.Helper()
	if _, err := f.store.DB().Exec(`UPDATE database_instances SET status = 'PENDING_DELETION' WHERE project_id = $1`, suspendedProject); err != nil {
		f.t.Fatal(err)
	}
	if err := f.deploys.StopProjectWorkloads(context.Background(), suspendedProject); err != nil {
		f.t.Fatal(err)
	}
}

// breakSecondApp leaves the second app failed and unable to start.
func (f *releaseFixture) breakSecondApp() {
	f.t.Helper()
	if _, err := f.store.DB().Exec(`UPDATE apps SET status = 'FAILED', doc = doc || '{"status":"FAILED"}' WHERE id = $1`, secondSuspendedApp); err != nil {
		f.t.Fatal(err)
	}
	f.cluster.PausedReplicas = 0
	f.cluster.AppResumeErr = errors.New("the image cannot be pulled")
}

func TestSuspensionPass_StartsNoAppInAProjectDeletedAfterTheRelease(t *testing.T) {
	f := newFinishFixture(t)
	f.suspend()
	f.release()
	f.deleteProject()
	f.pass(4)
	if f.cluster.running() != 0 {
		t.Errorf("%d apps run in a project its owner deleted", f.cluster.running())
	}
	f.pass(9)
	if f.noted() != 0 || f.cluster.running() != 0 {
		t.Errorf("after the quiet time: %d noted, %d apps run", f.noted(), f.cluster.running())
	}
}

func TestSuspensionPass_ARefusedReleaseStartsNoAppInADeletedProject(t *testing.T) {
	f := newFinishFixture(t)
	f.suspend()
	f.deleteProject()
	result, err := f.suspensions.Unsuspend(context.Background(), adminconsole.Actor{ID: platformAdminID}, testAliceID, "appeal")
	if err != nil {
		t.Fatal(err)
	}
	if f.cluster.running() != 0 || len(result.AppsRestored) != 0 || len(result.AppsFailed) != 0 {
		t.Errorf("%d apps run, restored %v, failed %v", f.cluster.running(), result.AppsRestored, result.AppsFailed)
	}
}

func TestSuspensionPass_AnAppThatCannotStartDoesNotKeepTheStartedOneOnTheList(t *testing.T) {
	f := newFinishFixture(t)
	f.suspend()
	f.release()
	f.breakSecondApp()
	f.pass(9)
	apps, err := f.hstore.AdminConsole.SuspendedApps(context.Background(), testAliceID)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, app := range apps {
		ids = append(ids, app.AppID)
	}
	if !slices.Equal(ids, []string{secondSuspendedApp}) || f.noted() != 1 {
		t.Fatalf("still to start: %v, noted %d; want only the broken app", ids, f.noted())
	}
	if _, err := f.deploys.StopApp(context.Background(), suspendedProject, suspendedApp); err != nil {
		t.Fatal(err)
	}
	f.pass(9)
	if got := f.app(suspendedApp).Status; got != apphost.StatusStopped {
		t.Errorf("an app stopped long after its start is started again: %s", got)
	}
}

// A server of the version before writes no note: an update has both running.
func TestSuspensionPass_ForgetsANoteTheOlderServerOvertook(t *testing.T) {
	run := func(f *releaseFixture, statements ...string) {
		for _, statement := range statements {
			if _, err := f.store.DB().Exec(statement, testAliceID); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	t.Run("released by the older server", func(t *testing.T) {
		f := newFinishFixture(t)
		f.suspend()
		run(f, `UPDATE users SET active = true WHERE id = $1`, `DELETE FROM abuse_suspensions WHERE user_id = $1`)
		f.pass(60)
		f.pass(60)
		f.wantAllOpen()
		if f.noted() != 0 {
			t.Error("the note is still there")
		}
	})
	t.Run("suspended by the older server", func(t *testing.T) {
		f := newFinishFixture(t)
		f.suspend()
		f.release()
		run(f, `UPDATE users SET active = false WHERE id = $1`, `INSERT INTO abuse_suspensions (user_id, email, reason, reason_code, suspended_at) VALUES ($1, 'x', 'r', 'other', now())`)
		f.pass(60)
		f.pass(60)
		f.wantAllClosed()
		if f.noted() != 0 {
			t.Error("the note is still there")
		}
	})
}

// While the pass closes, staff releases and suspends again, and that server dies right after writing it.
func TestSuspensionPass_ASuspensionMadeDuringThePassKeepsItsNote(t *testing.T) {
	f := newFinishFixture(t)
	f.suspend()
	f.hooks.after["public database port"] = func() {
		f.release()
		if err := f.hstore.AdminConsole.Suspend(context.Background(), adminconsole.Suspension{UserID: testAliceID, Email: "x", Reason: "again", Code: adminconsole.ReasonOther, At: time.Now()}, nil); err != nil {
			t.Error(err)
		}
	}
	f.pass(60)
	if f.noted() != 1 {
		t.Error("the new suspension lost its note")
	}
	f.pass(60)
	f.pass(60)
	f.wantAllClosed()
}

func TestSuspensionPass_AnAppThePlatformStoppedAfterTheReleaseStaysStopped(t *testing.T) {
	f := newFinishFixture(t)
	f.deploys.SetProxyGuard(abuse.NewAppGuard(nil)) // as cmd/server wires it
	f.suspend()
	f.release()
	if _, err := f.store.DB().Exec(`UPDATE app_deploys SET config = jsonb_set(config, '{env}', '[{"name":"LD_PRELOAD","kind":"literal","value":"/tmp/x.so"}]') WHERE app_id = $1`, suspendedApp); err != nil {
		t.Fatal(err)
	}
	if _, stopped, err := f.deploys.StopAppLoadingCode(context.Background(), suspendedProject, suspendedApp); err != nil || !stopped {
		t.Fatalf("not stopped by the platform: %v %v", stopped, err)
	}
	f.pass(4)
	if got := f.app(suspendedApp).Status; got != apphost.StatusStopped {
		t.Errorf("the platform stopped it, the pass made it %s", got)
	}
}

//go:build integration

package handler

import (
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// lastTry lets the day pass in which a release starts an app again: its next failed start is the last.
func (f *releaseFixture) lastTry() {
	f.t.Helper()
	if _, err := f.store.DB().Exec(`UPDATE abuse_suspension_apps SET failed_starts = 200 WHERE failed_starts > 0`); err != nil {
		f.t.Fatal(err)
	}
}

// givenUp releases an account whose apps cannot start and lets the release give them up.
func (f *releaseFixture) givenUp() {
	f.t.Helper()
	f.suspend()
	f.cluster.AppResumeErr = fmt.Errorf("%w: web ErrImagePull: 503", k8s.ErrAppRollout)
	f.release()
	f.lastTry()
	f.passOn(f.suspensions, 31)
	if f.notes() != "" || f.app(suspendedApp).Status != apphost.StatusFailed {
		f.t.Fatalf("not given up: rows %q, %s", f.notes(), f.app(suspendedApp).Status)
	}
	f.cluster.AppResumeErr = nil
}

func TestStaffsClickStartsAnAppThatWasGivenUp(t *testing.T) {
	f := revFixture(t)
	f.givenUp()
	detail, err := f.hstore.AdminConsole.ReadUserDetail(t.Context(), testAliceID)
	if err != nil || detail.Suspension.AppsGivenUp != 2 {
		t.Fatalf("the account page counts %+v, %v; want 2 apps given up", detail.Suspension, err)
	}
	f.release()
	f.wantAllOpen()
	f.passOn(f.suspensions, 9)
	detail, err = f.hstore.AdminConsole.ReadUserDetail(t.Context(), testAliceID)
	if err != nil || detail.Suspension.AppsGivenUp != 0 || f.notes() != "" || f.recordedToRestart() != 0 {
		t.Errorf("afterwards %+v %v, rows %q, on the list %d", detail.Suspension, err, f.notes(), f.recordedToRestart())
	}
}

// The owner starts a given up app and later pauses it: neither staff's click nor a new suspension and release starts it.
func TestAGivenUpAppItsOwnerTookOverIsTheirs(t *testing.T) {
	f := revFixture(t)
	f.givenUp()
	if _, err := f.deploys.ResumeApp(t.Context(), suspendedProject, suspendedApp, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.deploys.PauseApp(t.Context(), suspendedProject, suspendedApp); err != nil {
		t.Fatal(err)
	}
	f.release()
	f.suspend()
	f.release()
	if web, api := f.app(suspendedApp).Status, f.app(secondSuspendedApp).Status; web != apphost.StatusStopped || api != apphost.StatusRunning {
		t.Errorf("paused by its owner: %s, the other: %s", web, api)
	}
}

// A plan too small ends after three tries with the app paused; its owner starts it after the change.
func TestAnAppOverThePlanEndsAfterThreeTriesPaused(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.cluster.PausedReplicas = 1000
	f.release()
	for range 4 {
		f.passOn(f.suspensions, 31)
	}
	asked := 0
	for _, call := range f.cluster.CallLog() {
		if len(call) > 17 && call[:17] == "PausedAppReplicas" {
			asked++
		}
	}
	if status := f.app(suspendedApp).Status; status != apphost.StatusStopped || f.notes() != "" || asked != 6 {
		t.Fatalf("%s, rows %q, %d tries of two apps", status, f.notes(), asked)
	}
	f.cluster.PausedReplicas = 1
	if app, err := f.deploys.ResumeApp(t.Context(), suspendedProject, suspendedApp, "alice"); err != nil || app.Status != apphost.StatusRunning {
		t.Errorf("its owner's start after the change: %v %v", app, err)
	}
}

// A try that cannot be written down (full disk) is not taken as done: the release goes on and the app starts.
func TestATryThatCannotBeWrittenDownKeepsTheRelease(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.cluster.AppResumeErr = fmt.Errorf("%w: ErrImagePull", k8s.ErrAppRollout)
	if _, err := f.store.DB().Exec(`CREATE FUNCTION disk_full() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'could not extend file' USING ERRCODE = 'disk_full'; END $$;
		CREATE TRIGGER full_disk BEFORE UPDATE OF failed_starts ON abuse_suspension_apps FOR EACH ROW EXECUTE FUNCTION disk_full()`); err != nil {
		t.Fatal(err)
	}
	f.release()
	f.passOn(f.suspensions, 9)
	f.passOn(f.suspensions, 9)
	if f.notes() == "" {
		t.Fatal("the release was taken as done")
	}
	if _, err := f.store.DB().Exec(`DROP TRIGGER full_disk ON abuse_suspension_apps`); err != nil {
		t.Fatal(err)
	}
	f.cluster.AppResumeErr = nil
	f.passOn(f.suspensions, 9)
	f.wantAllOpen()
}

// The site's router and the image store are away together: the quick repeats for the site use up no start.
func TestASiteThatDoesNotOpenUsesUpNoStart(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.cluster.AppResumeErr = fmt.Errorf("%w: ErrImagePull", k8s.ErrAppRollout)
	f.port.failPublish(errors.New("the cluster does not answer"))
	f.release()
	for range 4 {
		f.passOn(f.suspensions, 1)
	}
	if n := f.starts(suspendedApp); n != 1 {
		t.Errorf("%d starts in four minutes, want the click's only", n)
	}
	f.port.failPublish(nil)
	f.cluster.AppResumeErr = nil
	f.passOn(f.suspensions, 9)
	f.passOn(f.suspensions, 9)
	f.wantAllOpen()
}

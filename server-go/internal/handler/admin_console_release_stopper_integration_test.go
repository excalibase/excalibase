//go:build integration

package handler

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

var bootFails = fmt.Errorf("%w: web CrashLoopBackOff", k8s.ErrAppRollout)

// Everybody who can stop an app does so while its release still owes it a start. Ours goes on, everybody else's stays;
// and the release ends.
func loadCode(t *testing.T, f *releaseFixture) {
	t.Helper()
	f.deploys.SetProxyGuard(abuse.NewAppGuard(nil))
	if _, err := f.store.DB().Exec(`UPDATE app_deploys SET config = jsonb_set(config, '{env}', '[{"name":"LD_PRELOAD","kind":"literal","value":"/tmp/x.so"}]') WHERE app_id = $1`, suspendedApp); err != nil {
		t.Fatal(err)
	}
}

func TestWhoStoppedAnAppDecidesWhatItsReleaseDoes(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		stop func(*testing.T, *releaseFixture) error
		want string
	}{
		"nobody": {func(*testing.T, *releaseFixture) error { return nil }, apphost.StatusRunning},
		"its owner": {func(_ *testing.T, f *releaseFixture) error {
			_, err := f.deploys.PauseApp(ctx, suspendedProject, suspendedApp)
			return err
		}, apphost.StatusStopped},
		"the crash guard": {func(_ *testing.T, f *releaseFixture) error {
			_, err := f.deploys.SuspendForCrashLoop(ctx, suspendedProject, suspendedApp, 10, time.Hour)
			return err
		}, apphost.StatusRunning},
		"the check for outside code": {func(t *testing.T, f *releaseFixture) error {
			loadCode(t, f)
			_, _, err := f.deploys.StopAppLoadingCode(ctx, suspendedProject, suspendedApp)
			return err
		}, apphost.StatusStopped},
		"a late stop of the suspension": {func(_ *testing.T, f *releaseFixture) error {
			_, err := f.deploys.StopApp(ctx, suspendedProject, suspendedApp)
			return err
		}, apphost.StatusRunning},
		"a deletion given up": {func(_ *testing.T, f *releaseFixture) error {
			return f.deploys.StopProjectWorkloads(ctx, suspendedProject)
		}, apphost.StatusRunning},
	} {
		t.Run(name, func(t *testing.T) {
			releaseAfterAStop(t, name, c.stop, c.want)
		})
	}
}

func releaseAfterAStop(t *testing.T, name string, stop func(*testing.T, *releaseFixture) error, want string) {
	t.Helper()
	f := revFixture(t)
	f.suspend()
	f.cluster.AppResumeErr = bootFails
	f.release()
	if err := stop(t, f); err != nil {
		t.Fatal(err)
	}
	f.cluster.AppResumeErr = nil
	for range 3 {
		f.passOn(f.suspensions, 31)
	}
	if got := f.app(suspendedApp).Status; got != want {
		t.Errorf("stopped by %s: %s, want %s", name, got, want)
	}
	if other := f.app(secondSuspendedApp).Status; other != apphost.StatusRunning || f.notes() != "" {
		t.Errorf("the other app %s, the release's row %q", other, f.notes())
	}
	before := f.app(suspendedApp).Status
	f.release()
	if got := f.app(suspendedApp).Status; got != before {
		t.Errorf("staff's second click made it %s", got)
	}
}

// Credit stops only what runs: an app of the release that just came up.
func TestAnAppCreditStoppedIsLeftToCredit(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.release()
	if _, err := f.deploys.PauseAppForCredit(t.Context(), suspendedProject, suspendedApp, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	f.passOn(f.suspensions, 4)
	f.passOn(f.suspensions, 9)
	if got := f.app(suspendedApp).Status; got != apphost.StatusStopped || f.notes() != "" {
		t.Errorf("%s, row %q", got, f.notes())
	}
}

// The owner's pause before the release got to the app: the app is already stopped, by the suspension.
func TestAnOwnersPauseOfAnAppNotYetStartedHolds(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.port.onRoute = func() {
		if _, err := f.deploys.PauseApp(context.Background(), suspendedProject, suspendedApp); err != nil {
			t.Error(err)
		}
	}
	f.release()
	f.passOn(f.suspensions, 9)
	if got := f.app(suspendedApp).Status; got != apphost.StatusStopped || f.notes() != "" {
		t.Errorf("%s, row %q", got, f.notes())
	}
	if _, err := f.deploys.ResumeApp(t.Context(), suspendedProject, suspendedApp, "alice"); err != nil || f.app(suspendedApp).Status != apphost.StatusRunning {
		t.Errorf("its owner cannot start it: %v", err)
	}
}

// An owner's pause cut off half way is finished by the suspension; the release leaves the app paused all the same.
func TestAnOwnersPauseASuspensionFinishedIsStillTheirs(t *testing.T) {
	f := revFixture(t)
	f.cluster.AppPodsGoneErr = errors.New("the server dies here")
	_, _ = f.deploys.PauseApp(t.Context(), suspendedProject, suspendedApp)
	f.cluster.AppPodsGoneErr = nil
	if got := f.app(suspendedApp).Status; got != apphost.StatusPausing {
		t.Fatalf("the case does not hold: %s", got)
	}
	f.suspend()
	f.release()
	f.passOn(f.suspensions, 9)
	if web, api := f.app(suspendedApp).Status, f.app(secondSuspendedApp).Status; web != apphost.StatusStopped || api != apphost.StatusRunning {
		t.Errorf("paused by its owner %s, the other %s", web, api)
	}
}

// Who stopped the app is written with the status or not at all, and an edit of the app does not lose it.
func TestTheNameOfTheStopperIsKept(t *testing.T) {
	f := revFixture(t)
	if _, err := f.store.DB().Exec(`CREATE FUNCTION disk_full() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'could not extend file' USING ERRCODE = 'disk_full'; END $$;
		CREATE TRIGGER full_disk BEFORE UPDATE OF doc ON apps FOR EACH ROW EXECUTE FUNCTION disk_full()`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.deploys.PauseApp(t.Context(), suspendedProject, suspendedApp); err == nil || f.app(suspendedApp).Status != apphost.StatusRunning {
		t.Errorf("a pause that cannot be written down: %v, %s", err, f.app(suspendedApp).Status)
	}
	if _, err := f.store.DB().Exec(`DROP TRIGGER full_disk ON apps`); err != nil {
		t.Fatal(err)
	}
	stale := f.app(suspendedApp)
	if _, err := f.deploys.PauseApp(t.Context(), suspendedProject, suspendedApp); err != nil {
		t.Fatal(err)
	}
	if err := f.apps.Update(stale, stale.Version); err != nil {
		t.Fatal(err)
	}
	var by string
	if err := f.store.DB().QueryRow(`SELECT COALESCE(doc->>'stoppedBy', '') FROM apps WHERE id = $1`, suspendedApp).Scan(&by); err != nil || by != "owner" {
		t.Errorf("after an edit it was stopped by %q, %v", by, err)
	}
}

// announced counts what the engine is told of the project: each time it closes every live connection of it.
type announced struct{ n int }

func (a *announced) AnnounceSuspensionChange(context.Context, string) error { a.n++; return nil }

// A broken app beside a healthy one: the passes that try it again cut nobody's live updates.
func TestAReleaseCutsNoLiveConnectionAfterTheClick(t *testing.T) {
	f := revFixture(t)
	bus := &announced{}
	f.suspensions.SetAnnouncer(bus)
	f.suspend()
	f.cluster.AppResumeErr = bootFails
	f.release()
	after := bus.n
	for range 6 {
		f.passOn(f.suspensions, 31)
	}
	if bus.n != after {
		t.Errorf("%d more announcements in 6 passes, each cuts the healthy project's connections", bus.n-after)
	}
}

// An app that runs belongs to nobody: a pause its owner took back long ago says nothing about a stop made since, also
// one of a server older than the name. Resumed or deployed again, it is the same.
func TestAPauseTakenBackDoesNotKeepAReleasedAppClosed(t *testing.T) {
	for _, deployed := range []bool{false, true} {
		for _, older := range []bool{false, true} {
			t.Run(fmt.Sprintf("deployed %v, stopped by an older server %v", deployed, older), func(t *testing.T) {
				pauseTakenBack(t, deployed, older)
			})
		}
	}
}

func pauseTakenBack(t *testing.T, deployed, older bool) {
	t.Helper()
	f := revFixture(t)
	if _, err := f.deploys.PauseApp(t.Context(), suspendedProject, suspendedApp); err != nil {
		t.Fatal(err)
	}
	if !deployed {
		if _, err := f.deploys.ResumeApp(t.Context(), suspendedProject, suspendedApp, "alice"); err != nil {
			t.Fatal(err)
		}
	} else {
		f.finishDeploy(apphost.StatusRunning)
	}
	if older {
		for _, statement := range []string{
			`INSERT INTO abuse_suspension_apps (user_id, project_id, app_id, app_name, previous_replicas, container_id) SELECT '` + testAliceID + `', project_id, id, 'web', 1, container_id FROM apps WHERE id = '` + suspendedApp + `'`,
			`UPDATE apps SET status = 'PAUSED', doc = jsonb_set(doc, '{status}', '"PAUSED"') WHERE id = '` + suspendedApp + `'`} {
			if _, err := f.store.DB().Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.suspend()
	f.release()
	f.passOn(f.suspensions, 9)
	if got := f.app(suspendedApp).Status; got != apphost.StatusRunning {
		t.Errorf("released and still %s", got)
	}
}

// A deploy of no copies is its owner's pause by another name.
func TestADeployOfNoCopiesIsAnOwnersPause(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.cluster.AppResumeErr = bootFails
	f.release()
	f.finishDeploy(apphost.StatusStopped)
	f.cluster.AppResumeErr = nil
	f.passOn(f.suspensions, 31)
	f.passOn(f.suspensions, 9)
	if got := f.app(suspendedApp).Status; got != apphost.StatusStopped || f.notes() != "" {
		t.Errorf("%s, row %q", got, f.notes())
	}
}

// finishDeploy ends a deploy of the app its owner made, as the deploy service does.
func (f *releaseFixture) finishDeploy(status string) {
	f.t.Helper()
	if _, err := f.store.DB().Exec(`UPDATE app_deploys SET status = 'rolling' WHERE app_id = $1`, suspendedApp); err != nil {
		f.t.Fatal(err)
	}
	var id string
	if err := f.store.DB().QueryRow(`SELECT id FROM app_deploys WHERE app_id = $1 ORDER BY created_at DESC LIMIT 1`, suspendedApp).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	if err := apphost.NewPostgresDeployStore(f.store.DB()).Finish(id, apphost.DeployStatusSucceeded, "", time.Now(), status); err != nil {
		f.t.Fatal(err)
	}
	if got := f.app(suspendedApp).Status; got != status {
		f.t.Fatalf("the case does not hold: %s", got)
	}
}

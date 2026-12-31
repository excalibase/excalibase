//go:build integration

package handler

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A released app crashes because something of ours is away. The platform's crash guard stops it within the hour, by
// the same PauseApp its owner uses. The outage ends: the release, or at least staff's click, has to open the app.
func TestAnAppTheCrashGuardStoppedDuringTheReleaseOpensAfterwards(t *testing.T) {
	for _, guard := range []bool{false, true} {
		t.Run(fmt.Sprintf("crash guard %v", guard), func(t *testing.T) {
			opensAfterTheCrashGuard(t, guard)
		})
	}
}

func opensAfterTheCrashGuard(t *testing.T, guard bool) {
	t.Helper()
	f := revFixture(t)
	f.suspend()
	f.cluster.AppResumeErr = fmt.Errorf("%w: web CrashLoopBackOff", k8s.ErrAppRollout)
	f.release()
	listed, err := f.apps.ListSuspendable()
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, app := range listed {
		seen = seen || app.ID == suspendedApp
	}
	t.Logf("app %s after the first start; the crash guard looks at it: %v", f.app(suspendedApp).Status, seen)
	if guard {
		if _, err := f.deploys.SuspendForCrashLoop(context.Background(), suspendedProject, suspendedApp, 5, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	f.cluster.AppResumeErr = nil
	for range 3 {
		f.passOn(f.suspensions, 31)
	}
	t.Logf("outage over, 3 passes: guarded app %s, the other %s, rows %q", f.app(suspendedApp).Status, f.app(secondSuspendedApp).Status, f.notes())
	detail, err := f.hstore.AdminConsole.ReadUserDetail(t.Context(), testAliceID)
	if err != nil {
		t.Fatal(err)
	}
	before := f.app(suspendedApp).Status
	f.release()
	f.passOn(f.suspensions, 9)
	t.Logf("account page: %d given up; after staff's click: %s", detail.Suspension.AppsGivenUp, f.app(suspendedApp).Status)
	if got := f.app(suspendedApp).Status; before != apphost.StatusRunning || got != apphost.StatusRunning {
		t.Errorf("a released customer's app stays closed: %s by itself, %s after staff's click", before, got)
	}
}

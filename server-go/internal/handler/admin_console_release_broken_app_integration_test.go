//go:build integration

package handler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func (f *releaseFixture) starts(appID string) int {
	n := 0
	for _, call := range f.cluster.CallLog() {
		if strings.HasPrefix(call, "ResumeAppWorkload:") && strings.HasSuffix(call, "/"+appID) {
			n++
		}
	}
	return n
}

// A release whose apps never come up for a day: then nothing is owed, and both read FAILED. broken is
// what the cluster answers; before says the apps were FAILED already when the account was suspended.
func TestABrokenAppIsStartedForADayAndStaysFailed(t *testing.T) {
	for _, before := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed already before the suspension %v", before), func(t *testing.T) {
			brokenAppForADay(t, before)
		})
	}
}

func brokenAppForADay(t *testing.T, before bool) {
	t.Helper()
	f := revFixture(t)
	if before {
		if _, err := f.store.DB().Exec(`UPDATE apps SET status = 'FAILED', doc = doc || '{"status":"FAILED"}'`); err != nil {
			t.Fatal(err)
		}
	}
	f.suspend()
	f.wantAllClosed()
	f.cluster.AppResumeErr = fmt.Errorf("%w: CrashLoopBackOff", k8s.ErrAppRollout)
	f.release()
	for range 3 {
		f.passOn(f.suspensions, 31)
	}
	if f.notes() == "" || f.starts(suspendedApp) != 4 {
		t.Fatalf("after 4 starts: rows %q, %d made", f.notes(), f.starts(suspendedApp))
	}
	f.lastTry()
	f.passOn(f.suspensions, 31)
	f.passOn(f.suspensions, 31)
	for _, app := range []string{suspendedApp, secondSuspendedApp} {
		if n, status := f.starts(app), f.app(app).Status; n != 5 || status != apphost.StatusFailed {
			t.Errorf("%s: %d starts, %s", app, n, status)
		}
	}
	if f.notes() != "" || f.recordedToRestart() != 2 || f.sites.isShut() || f.port.isShut() || f.functionsShut() {
		t.Errorf("rows %q, apps owed %d, sites shut %v", f.notes(), f.recordedToRestart(), f.sites.isShut())
	}
}

// An app that was FAILED before and was never stopped is owed nothing: "not paused" ends the release too.
func TestAFailedAppThatWasNeverStoppedEndsTheRelease(t *testing.T) {
	f := revFixture(t)
	if _, err := f.server(1).Suspend(context.Background(), revActor, testAliceID, adminconsole.Reason{Text: "abuse", Code: adminconsole.ReasonOther}); err == nil {
		t.Fatal("the server should have died after the first write")
	}
	if _, err := f.store.DB().Exec(`UPDATE apps SET status = 'FAILED', doc = doc || '{"status":"FAILED"}'; INSERT INTO abuse_suspension_apps (user_id, project_id, app_id, app_name, previous_replicas, container_id) SELECT '` + testAliceID + `', project_id, id, 'web', 1, container_id FROM apps WHERE id = '` + suspendedApp + `'`); err != nil {
		t.Fatal(err)
	}
	f.cluster.AppResumeErr = k8s.ErrAppNotPaused
	f.release()
	f.passOn(f.suspensions, 31)
	f.lastTry()
	f.passOn(f.suspensions, 31)
	if f.notes() != "" || f.app(suspendedApp).Status != apphost.StatusFailed {
		t.Errorf("rows %q, app %s", f.notes(), f.app(suspendedApp).Status)
	}
}

// A cluster that does not answer is no try: ten passes later the release still owes both, and they start once it is back.
func TestAClusterAwayForLongIsNoTry(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.cluster.AppResumeErr = errors.New("dial tcp: connection refused")
	f.release()
	for range 10 {
		f.passOn(f.suspensions, 9)
	}
	if f.notes() == "" {
		t.Fatal("given up while the cluster was away")
	}
	f.cluster.AppResumeErr = nil
	f.passOn(f.suspensions, 9)
	f.passOn(f.suspensions, 9)
	f.wantAllOpen()
	if f.notes() != "" {
		t.Errorf("rows %q", f.notes())
	}
}

// The release's start of an app is under way when the account is suspended again: the stop waits for its turn.
func TestAStartUnderWayAtANewSuspensionEndsClosed(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	in, hold := make(chan struct{}), make(chan struct{})
	f.cluster.onResume = func() { close(in); <-hold }
	released := make(chan struct{})
	go func() { f.release(); close(released) }()
	<-in
	suspended := make(chan struct{})
	go func() { f.suspend(); close(suspended) }()
	f.waitFor("the new suspension to be written", func() bool {
		var n int
		err := f.store.DB().QueryRow(`SELECT count(*) FROM abuse_suspensions`).Scan(&n)
		return err == nil && n > 0
	})
	close(hold)
	<-released
	<-suspended
	f.wantAllClosed()
	f.passOn(f.suspensions, 3)
	f.passOn(f.suspensions, 9)
	f.wantAllClosed()
	if f.notes() != "" {
		t.Errorf("rows %q", f.notes())
	}
}

// The click's opening lands on an account suspended again; that server lives, but closing it again fails.
func TestAnOpeningWhoseClosingAgainFailsIsClosedByThePass(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.sites.onRoute = func() {
		f.suspend()
		f.passOn(f.server(-1), 9)
		if f.notes() != "" {
			t.Fatal("the closing row should be gone: the opening ignored its limit")
		}
		f.sites.failUnroute(errors.New("the router does not answer"))
	}
	_, _ = f.server(-1).Unsuspend(context.Background(), revActor, testAliceID, "ok")
	if f.sites.isShut() {
		t.Fatal("the closing again was meant to fail")
	}
	f.sites.failUnroute(nil)
	if f.notes() == "" {
		t.Error("open on a suspended account, and nothing says so")
	}
	next := f.server(-1)
	for _, minutes := range []int{3, 9} {
		f.passOn(next, minutes)
	}
	f.wantAllClosed()
}

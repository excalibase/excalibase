//go:build integration

package handler

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// The second suspension reads the apps the first one stopped as paused; a release while it runs starts them all the same.
func TestSuspendRelease_ASecondSuspensionOpensAgainWhatTheFirstStopped(t *testing.T) {
	for _, hanging := range stopOrder {
		t.Run(hanging, func(t *testing.T) {
			f := newReleaseFixture(t)
			f.suspend()
			f.hooks.hang[hanging] = f.release

			f.suspend()

			f.wantAllOpen()
			owed := f.owedAfterTheQuietTime()
			if owed != 0 {
				t.Errorf("%d apps still recorded to start again, want none", owed)
			}
		})
	}
}

func TestSuspendRelease_ASecondSuspensionLeavesAnOwnersPausedAppPaused(t *testing.T) {
	for _, hanging := range stopOrder {
		t.Run(hanging, func(t *testing.T) {
			f := newReleaseFixture(t)
			if _, err := f.deploys.PauseApp(context.Background(), suspendedProject, secondSuspendedApp); err != nil {
				t.Fatal(err)
			}
			f.suspend()
			f.hooks.hang[hanging] = f.release

			f.suspend()

			if web, api := f.app(suspendedApp).Status, f.app(secondSuspendedApp).Status; web != apphost.StatusRunning || api != apphost.StatusStopped {
				t.Errorf("web %s, api (paused by its owner) %s, want running and paused", web, api)
			}
		})
	}
}

func TestSuspendRelease_ASecondSuspensionStopsAllWhenTheRecordedAppsCannotBeRead(t *testing.T) {
	f := newReleaseFixture(t)
	f.suspend()
	f.hstore.rowsErr = errors.New("the database is down")

	f.suspend()

	f.wantAllClosed()
	f.hstore.rowsErr = nil
	f.release()
	f.wantAllOpen()
}

// suspendBeside suspends on another goroutine and returns once that suspension has recorded its apps; the
// returned wait ends when it has stopped everything.
func (f *releaseFixture) suspendBeside() (start, wait func()) {
	done := make(chan struct{})
	start = func() {
		go func() { defer close(done); f.suspend() }()
		f.waitFor("the second suspension to record", func() bool {
			var suspended int
			err := f.store.DB().QueryRow(`SELECT count(*) FROM abuse_suspensions`).Scan(&suspended)
			return err == nil && suspended == 1 && f.recordedToRestart() == 2
		})
	}
	wait = func() {
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			f.t.Fatal("the second suspension never ran or never ended")
		}
	}
	return start, wait
}

func TestSuspendRelease_SuspendedWhileAnAppIsStartedKeepsItToStartAgain(t *testing.T) {
	for _, by := range []string{"the release", "the reopen of a late stop"} {
		t.Run(by, func(t *testing.T) {
			f := newReleaseFixture(t)
			second, wait := f.suspendBeside()
			if by == "the release" {
				f.suspend()
				f.cluster.onResume = second
				f.release()
			} else {
				f.hooks.hang["web"] = func() { f.release(); f.cluster.onResume = second }
				f.suspend()
			}
			wait()

			f.wantAllClosed()
			if f.recordedToRestart() != 2 {
				t.Errorf("%d apps recorded to start again, want 2", f.recordedToRestart())
			}
			f.release()
			f.wantAllOpen()
		})
	}
}

// A suspension that runs to its end between an app's start and the drop of its row still needs that row.
func TestSuspendRelease_SuspendedBeforeAStartedAppsRowIsDroppedKeepsTheRow(t *testing.T) {
	f := newReleaseFixture(t)
	f.suspend()
	f.hstore.beforeForget = func() { f.suspend() }
	f.release()

	f.wantAllClosed()
	if f.recordedToRestart() != 2 {
		t.Errorf("%d apps recorded to start again, want 2", f.recordedToRestart())
	}
	f.release()
	f.wantAllOpen()
}

// whileOpening runs hook once, inside the call that opens the named surface again: after its check of the account.
func (f *releaseFixture) whileOpening(surface string, hook func()) {
	switch surface {
	case "sites":
		f.sites.onRoute = hook
	case "function runtime":
		f.cluster.onRestart = hook
	default:
		f.port.onRoute = hook
	}
}

// A suspension made while a release is opening must not be left open by that release.
func TestSuspendRelease_SuspendedAgainWhileTheReleaseOpensStaysClosed(t *testing.T) {
	for _, opening := range stopOrder[2:] {
		t.Run(opening, func(t *testing.T) {
			f := newReleaseFixture(t)
			f.suspend()
			f.whileOpening(opening, func() { f.suspend() })

			f.release()

			f.wantAllClosed()
			f.release()
			f.wantAllOpen()
		})
	}
}

// The release closes again for that second suspension; released once more meanwhile, nothing stays closed.
func TestSuspendRelease_ReleasedAgainWhileTheReleaseClosesAgainEndsOpen(t *testing.T) {
	for _, closing := range stopOrder[2:] {
		t.Run(closing, func(t *testing.T) {
			f := newReleaseFixture(t)
			f.suspend()
			f.whileOpening(closing, func() {
				f.suspend()
				f.hooks.hang[closing] = f.release
			})

			f.release()

			f.wantAllOpen()
		})
	}
}

func TestSuspendRelease_AReleaseSaysWhenItCannotAskWhetherTheAccountWasSuspendedAgain(t *testing.T) {
	f := newReleaseFixture(t)
	f.suspend()
	f.whileOpening("sites", func() { f.hstore.findErr = errors.New("the database is down") })

	result, err := f.suspensions.Unsuspend(context.Background(), adminconsole.Actor{ID: platformAdminID}, testAliceID, "appeal")

	if err != nil || len(result.ServingFailed) == 0 || !strings.Contains(result.ServingFailed[0].Reason, "check the account") {
		t.Errorf("unsuspend = %+v, %v, want the sites named with what to do", result, err)
	}
}

// What cannot be closed again is named, so the account is not taken for closed.
func TestSuspendRelease_AReleaseNamesWhatItCannotCloseAgain(t *testing.T) {
	f := newReleaseFixture(t)
	f.suspend()
	f.whileOpening("function runtime", func() {
		f.suspend()
		f.cluster.WithdrawErr = errors.New("the API server is down")
	})

	result, err := f.suspensions.Unsuspend(context.Background(), adminconsole.Actor{ID: platformAdminID}, testAliceID, "appeal")

	if err != nil || len(result.ServingFailed) == 0 || !strings.Contains(result.ServingFailed[0].Reason, "API server is down") {
		t.Errorf("unsuspend = %+v, %v, want the function runtime named", result, err)
	}
}

// The release finds web still running and drops its row; the old stop then lands, and the next suspension
// reads web as paused. The stop that closed it has to write the row again.
func TestSuspendRelease_AStopThatLandsAfterTheReleaseAndTheNextSuspensionKeepsTheApp(t *testing.T) {
	for name, earlier := range map[string]int{"a first suspension": 0, "a second suspension": 1} {
		t.Run(name, func(t *testing.T) {
			f := newReleaseFixture(t)
			for range earlier {
				f.suspend()
			}
			committed, stopped, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			f.hooks.hang["web"] = func() {
				f.release()
				f.hstore.beforeList = func() { close(committed); <-stopped }
				go func() { defer close(done); f.suspend() }()
				<-committed
			}
			f.hooks.after["web"] = func() { close(stopped) }

			f.suspend()
			<-done

			f.wantAllClosed()
			f.release()
			f.wantAllOpen()
		})
	}
}

// The row cannot be written after the stop: the answer says what the release will not do.
func TestSuspend_AStoppedAppThatCannotBeNotedIsNamed(t *testing.T) {
	f := newReleaseFixture(t)
	f.hooks.after["web"] = func() { f.hstore.recordErr = errors.New("the disk is full") }

	result := f.suspend()

	if len(result.AppsFailed) == 0 || !strings.Contains(result.AppsFailed[0].Reason, "resume it after the release") {
		t.Errorf("apps failed = %+v, want web named with what to do", result.AppsFailed)
	}
}

// Suspended again while a late stop is being undone, and released once more while that is closed again.
func TestSuspendRelease_AFourthClickWhileAReopenClosesAgainEndsOpen(t *testing.T) {
	for _, surface := range stopOrder[2:] {
		t.Run(surface, func(t *testing.T) {
			f := newReleaseFixture(t)
			f.hooks.hang[surface] = func() {
				f.release()
				f.whileOpening(surface, func() {
					f.suspend()
					f.hooks.hang[surface] = f.release
				})
			}

			f.suspend()

			f.wantAllOpen()
		})
	}
}

// A release that has nothing to start closes the runtime again for a new suspension, which pauses the apps;
// released once more meanwhile, they have to come back.
func TestSuspendRelease_AnEmptyReleaseThatClosesTheRuntimeAgainKeepsTheApps(t *testing.T) {
	for _, listed := range []string{"the new suspension has listed them", "it has not listed them yet"} {
		t.Run(listed, func(t *testing.T) {
			f := newReleaseFixture(t)
			committed, closed, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			f.whileOpening("function runtime", func() {
				if listed == "the new suspension has listed them" {
					f.suspend()
					close(done)
					f.hooks.hang["function runtime"] = f.release
					return
				}
				f.hstore.beforeList = func() { close(committed); <-closed }
				go func() { defer close(done); f.suspend() }()
				<-committed
				f.hooks.after["function runtime"] = func() { close(closed) }
			})

			f.release()
			<-done

			if listed == "it has not listed them yet" {
				f.wantAllClosed()
				f.release()
			}
			f.wantAllOpen()
		})
	}
}

// The runtime stop lands after the release dropped the rows and pauses the apps the next suspension then reads.
func TestSuspendRelease_ARuntimeStopThatLandsAfterTheNextSuspensionKeepsTheApps(t *testing.T) {
	f := newReleaseFixture(t)
	f.suspend()
	committed, closed, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	f.hooks.hang["function runtime"] = func() {
		f.release()
		f.hstore.beforeList = func() { close(committed); <-closed }
		go func() { defer close(done); f.suspend() }()
		<-committed
		f.hooks.after["function runtime"] = func() { close(closed) }
	}

	f.suspend()
	<-done

	f.wantAllClosed()
	f.release()
	f.wantAllOpen()
}

// The rows cannot be written while the release closes again: it closes all the same and says what to do.
func TestSuspendRelease_AReleaseThatCannotNoteWhatItClosesAgainSaysSo(t *testing.T) {
	f := newReleaseFixture(t)
	f.whileOpening("function runtime", func() {
		f.suspend()
		f.hstore.recordErr = errors.New("the disk is full")
	})

	result, err := f.suspensions.Unsuspend(context.Background(), adminconsole.Actor{ID: platformAdminID}, testAliceID, "appeal")

	if err != nil || len(result.ServingFailed) == 0 || !strings.Contains(result.ServingFailed[0].Reason, "resume them after the release") {
		t.Errorf("unsuspend = %+v, %v, want the function runtime named with what to do", result, err)
	}
	f.wantAllClosed()
}

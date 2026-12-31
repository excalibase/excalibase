//go:build integration

package handler

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func (f *releaseFixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

// deleteAndUndo deletes the project of a released account and takes that back: its apps are left to their owner.
func (f *releaseFixture) deleteAndUndo() {
	f.t.Helper()
	ctx := f.t.Context()
	f.must(f.deploys.MarkAppsForDeletion(ctx, suspendedProject))
	f.projectStatus("PENDING_DELETION")
	f.must(f.deploys.StopProjectWorkloads(ctx, suspendedProject))
	f.must(f.deploys.LeaveAppsToTheirOwner(ctx, suspendedProject))
	f.projectStatus("ACTIVE")
}

// The owner deletes the project of a released account, undoes it and answers "keep it paused". Nothing may start it.
func TestKeepPausedAfterAnUndoneDeletionHolds(t *testing.T) {
	for name, click := range map[string]func(*releaseFixture) error{
		"control, the pause click": func(f *releaseFixture) error {
			_, err := f.deploys.PauseApp(f.t.Context(), suspendedProject, suspendedApp)
			return err
		},
		"keep paused": func(f *releaseFixture) error {
			_, err := f.deploys.KeepAppPaused(f.t.Context(), suspendedProject, suspendedApp)
			return err
		},
		"no click, left to its owner": func(*releaseFixture) error { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			f := revFixture(t)
			f.suspend()
			f.release()
			if f.app(suspendedApp).Status != apphost.StatusRunning {
				t.Fatal("the case does not hold: web does not run")
			}
			f.deleteAndUndo()
			f.must(click(f))
			f.passOn(f.suspensions, 3)
			f.passOn(f.suspensions, 9)
			if after := f.app(suspendedApp).Status; after != apphost.StatusStopped {
				t.Errorf("the pass started it: %s", after)
			}
		})
	}
}

// The same with a start still owed for a day: the app was FAILED at the deletion, so it has no mark.
func TestKeepPausedWhileAStartIsStillOwed(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.cluster.AppResumeErr = bootFails
	f.release()
	f.deleteAndUndo()
	_, err := f.deploys.KeepAppPaused(t.Context(), suspendedProject, suspendedApp)
	f.must(err)
	f.cluster.AppResumeErr = nil
	f.passOn(f.suspensions, 31)
	if got := f.app(suspendedApp).Status; got != apphost.StatusStopped {
		t.Errorf("answered PAUSED, then started: %s", got)
	}
}

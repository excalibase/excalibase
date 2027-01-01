//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/creditzero"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const stopperApp = "app-big"

// newStopperRig is an org out of credit past its grace with one running app, over the real platform database.
func newStopperRig(t *testing.T, person string) (rig *lifecycleRig, project string, row creditzero.Paused) {
	t.Helper()
	rig, project = newLifecycleRig(t, person), "proj-"+person
	newDatabase(t, rig.store, project, rig.org)
	rig.app(t, project, stopperApp)
	rig.outOfCreditPastGrace(t)
	return rig, project, creditzero.Paused{Kind: creditzero.KindApp, ProjectID: project, ServiceID: stopperApp, Name: stopperApp}
}

// creditIsBack is new credit and the next pass, on a server that knows nothing of the passes before.
func (r *lifecycleRig) creditIsBack(t *testing.T) {
	t.Helper()
	fund(t, r.store, r.org, 5)
	if err := zeroEnforcer(r.store, r.workload, zeroGate()).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (r *lifecycleRig) wantApp(t *testing.T, project, status string, rows int) {
	t.Helper()
	if got := r.appStatus(t, project, stopperApp); got != status {
		t.Errorf("with new credit the app is %s, want %s", got, status)
	}
	if left := r.rows(t); len(left) != rows {
		t.Errorf("%d notes are left, want %d: %+v", len(left), rows, left)
	}
}

// stopAs stops the app to the end in the name of by: its owner through the page's own pause.
func (r *lifecycleRig) stopAs(t *testing.T, project string, by apphost.StoppedBy) {
	t.Helper()
	var err error
	if by == apphost.StopByOwner {
		_, err = r.workload.apps.PauseApp(context.Background(), project, stopperApp)
	} else {
		apps := apphost.NewPostgresAppStore(r.store.db)
		_, stopErr := apps.Stop(project, stopperApp, []string{apphost.StatusRunning}, by)
		_, endErr := apps.Transition(project, stopperApp, []string{apphost.StatusPausing}, apphost.StatusStopped)
		err = errors.Join(stopErr, endErr)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// The server is lost after it noted the app and before it stopped it. Whoever stops the app then decides over it.
func TestNewCreditLeavesAnAppAloneThatCreditOnlyMeantToStop(t *testing.T) {
	ctx := context.Background()
	for _, by := range []apphost.StoppedBy{apphost.StopByOwner, apphost.StopBySuspension, apphost.StopByCrashGuard} {
		t.Run(string(by), func(t *testing.T) {
			rig, project, row := newStopperRig(t, "zm"+string(by[:2]))
			if err := rig.zero.RecordPause(ctx, rig.org, row); err != nil {
				t.Fatal(err)
			}
			rig.stopAs(t, project, by)
			if held, err := rig.zero.HeldForCredit(ctx, project, stopperApp); err != nil || held {
				t.Errorf("credit holds an app it did not stop: %t %v", held, err)
			}
			rig.creditIsBack(t)
			rig.wantApp(t, project, apphost.StatusStopped, 0)
		})
	}
}

// Another server takes the note for stale, since the app still runs, and the stop then lands: the server that made
// it is lost before it can note it again, and the stop is finished by somebody else.
func TestNewCreditStartsAnAppWhoseStopAnotherServerFinished(t *testing.T) {
	ctx := context.Background()
	rig, project, row := newStopperRig(t, "zn1")
	apps := apphost.NewPostgresAppStore(rig.store.db)
	if err := rig.zero.RecordPause(ctx, rig.org, row); err != nil {
		t.Fatal(err)
	}
	if err := rig.zero.ForgetPause(ctx, rig.org, row); err != nil {
		t.Fatal(err)
	}
	if _, err := apps.Stop(project, stopperApp, []string{apphost.StatusRunning}, apphost.StopByCredit); err != nil {
		t.Fatal(err)
	}
	if app, err := rig.workload.apps.StopApp(ctx, project, stopperApp); err != nil || app.Status != apphost.StatusStopped || app.StoppedBy != apphost.StopByCredit {
		t.Fatalf("the finished stop: %+v %v", app, err)
	}
	for range 2 { // while there is no credit it stays stopped, and is noted once
		if err := zeroEnforcer(rig.store, rig.workload, zeroGate()).Pass(ctx); err != nil {
			t.Fatal(err)
		}
		rig.wantApp(t, project, apphost.StatusStopped, 1)
	}
	if rows := rig.rows(t); len(rows) == 1 && (rows[0].Name != stopperApp || rows[0].ContainerID == "" || rows[0].State != creditzero.HoldPaused) {
		t.Errorf("the note: %+v", rows[0])
	}
	rig.creditIsBack(t)
	rig.wantApp(t, project, apphost.StatusRunning, 0)
}

// The reverse: what credit did stop starts again, also when an older server stopped it, which wrote no name.
func TestNewCreditStartsWhatCreditStopped(t *testing.T) {
	ctx := context.Background()
	for name, older := range map[string]bool{"zr1": false, "zr2": true} {
		t.Run(name, func(t *testing.T) {
			rig, project, row := newStopperRig(t, name)
			_, err := rig.workload.apps.PauseAppForCredit(ctx, project, stopperApp, func() error { return rig.zero.RecordPause(ctx, rig.org, row) })
			if err != nil {
				t.Fatal(err)
			}
			if older {
				if _, err := rig.store.seed().Exec(`UPDATE apps SET doc = doc - 'stoppedBy' WHERE project_id = $1`, project); err != nil {
					t.Fatal(err)
				}
			}
			if held, err := rig.zero.HeldForCredit(ctx, project, stopperApp); err != nil || !held {
				t.Errorf("held for credit: %t %v", held, err)
			}
			rig.creditIsBack(t)
			rig.wantApp(t, project, apphost.StatusRunning, 0)
		})
	}
}

// Its owner pauses an app credit had stopped: it is the owner's from then on.
func TestNewCreditLeavesAnAppItsOwnerPausedAfterwards(t *testing.T) {
	ctx := context.Background()
	rig, project, row := newStopperRig(t, "zo1")
	if _, err := rig.workload.apps.PauseAppForCredit(ctx, project, stopperApp, func() error { return rig.zero.RecordPause(ctx, rig.org, row) }); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.workload.apps.PauseApp(ctx, project, stopperApp); err != nil {
		t.Fatal(err)
	}
	rig.creditIsBack(t)
	rig.wantApp(t, project, apphost.StatusStopped, 0)
}

// The owner may pause the app after the pass has read the notes: the start looks again under the app's lease.
func TestNewCreditLooksAgainBeforeItStartsAnApp(t *testing.T) {
	ctx := context.Background()
	rig, project, row := newStopperRig(t, "zq1")
	if _, err := rig.workload.apps.PauseAppForCredit(ctx, project, stopperApp, func() error { return rig.zero.RecordPause(ctx, rig.org, row) }); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.workload.apps.PauseApp(ctx, project, stopperApp); err != nil {
		t.Fatal(err)
	}
	_ = rig.workload.Resume(ctx, row)
	if got := rig.appStatus(t, project, stopperApp); got != apphost.StatusStopped {
		t.Errorf("the app its owner paused is %s", got)
	}
}

// New credit starts nothing in a project that waits for its deletion, and the note stays for a deletion taken back.
func TestNewCreditWaitsForAProjectThatIsBeingDeleted(t *testing.T) {
	ctx := context.Background()
	rig, project, row := newStopperRig(t, "zd1")
	if _, err := rig.workload.apps.PauseAppForCredit(ctx, project, stopperApp, func() error { return rig.zero.RecordPause(ctx, rig.org, row) }); err != nil {
		t.Fatal(err)
	}
	setStatus := func(status string) {
		if _, err := rig.store.seed().Exec(`UPDATE database_instances SET status = $2 WHERE project_id = $1`, project, status); err != nil {
			t.Fatal(err)
		}
	}
	setStatus(string(domain.StatusPendingDeletion))
	rig.creditIsBack(t)
	rig.wantApp(t, project, apphost.StatusStopped, 1)
	setStatus(string(domain.StatusActive))
	rig.creditIsBack(t)
	rig.wantApp(t, project, apphost.StatusRunning, 0)
}

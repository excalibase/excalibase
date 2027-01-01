package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// whileStopping runs act once, when the deletion has stopped the apps and not yet scheduled the project.
type whileStopping struct {
	*AppDeployService
	act func()
}

func (w *whileStopping) StopProjectWorkloads(ctx context.Context, projectID string) error {
	err := w.AppDeployService.StopProjectWorkloads(ctx, projectID)
	if w.act != nil {
		w.act()
		w.act = nil
	}
	return err
}

// A project kept by its protection serves again: the app that ran runs, the one its owner had paused stays paused.
// One whose protection was refused is scheduled, with its apps stopped.
func TestProtectingAProjectWithoutADatabaseWhileItsAppsStopLeavesNoneBehind(t *testing.T) {
	setProtection := func(t *testing.T, l *undoneLab, on bool) {
		t.Helper()
		row, err := l.store.FindByProjectID(l.project)
		if err != nil {
			t.Fatal(err)
		}
		row.DeletionProtection = boolPtr(on)
		if err := l.store.Update(row); err != nil {
			t.Fatal(err)
		}
	}
	for name, protect := range map[string]func(*testing.T, *undoneLab) error{
		"by its owner's click": func(_ *testing.T, l *undoneLab) error { return l.svc.SetDeletionProtection(l.project, true) },
		"by a server of the version before": func(t *testing.T, l *undoneLab) error {
			setProtection(t, l, true)
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newUndoneLabOf(t, "app-only")
			setProtection(t, l, false)
			var refused error
			l.svc.SetProjectWorkloadStopper(&whileStopping{l.apps.svc, func() {
				l.requireStatus(t, apphost.StatusStopped)
				refused = protect(t, l)
			}})

			_, err := l.svc.ScheduleDeletion(context.Background(), l.project, DeprovisionOptions{})
			row, readErr := l.store.FindByProjectID(l.project)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if refused != nil {
				if err != nil || row.Status != string(domain.StatusPendingDeletion) || isProtected(row) {
					t.Fatalf("protect: %v, delete: %v, %s, protected %t; want it scheduled", refused, err, row.Status, isProtected(row))
				}
				l.requireStatus(t, apphost.StatusStopped)
				return
			}
			if !errors.Is(err, ErrDeletionProtected) || row.Status != string(domain.StatusActive) || !isProtected(row) {
				t.Fatalf("delete: %v, %s, protected %t; want it refused, running and protected", err, row.Status, isProtected(row))
			}
			l.requireStatus(t, apphost.StatusRunning)
		})
	}
}

// stoppedBefore puts an app into the project that somebody had stopped before the delete.
func (l *undoneLab) stoppedBefore(by apphost.StoppedBy) string {
	app := sampleDeployAppWithID("app-stopped-by-" + string(by))
	app.ProjectID, app.Status, app.StoppedBy = l.project, apphost.StatusStopped, by
	l.apps.apps.apps[l.project+"/"+app.ID] = app
	return app.ID
}

// A delete that does not happen gives the project back as it was: the app it stopped runs again, and one stopped before
// stays stopped and keeps the name of who stopped it, which says who may start it. A delete that was scheduled and then
// cancelled by the customer starts none, as before, and keeps the same names.
func TestAnAppStoppedBeforeADeleteKeepsWhoStoppedIt(t *testing.T) {
	for name, tc := range map[string]struct {
		act func(*testing.T, *undoneLab)
		ran string
	}{
		"given back": {func(t *testing.T, l *undoneLab) {
			on := func() {
				row, err := l.store.FindByProjectID(l.project)
				if err != nil {
					t.Fatal(err)
				}
				row.DeletionProtection = boolPtr(true)
				if err := l.store.Update(row); err != nil {
					t.Fatal(err)
				}
			}
			l.svc.SetProjectWorkloadStopper(&whileStopping{l.apps.svc, on})
			if _, err := l.svc.ScheduleDeletion(context.Background(), l.project, DeprovisionOptions{}); !errors.Is(err, ErrDeletionProtected) {
				t.Fatalf("delete: %v, want it refused", err)
			}
		}, apphost.StatusRunning},
		"scheduled and cancelled": {func(t *testing.T, l *undoneLab) { l.deleteAndUndo(t) }, apphost.StatusStopped},
	} {
		t.Run(name, func(t *testing.T) {
			l := newUndoneLabOf(t, "app-only")
			stopped := map[string]apphost.StoppedBy{}
			for _, by := range []apphost.StoppedBy{apphost.StopByOwner, apphost.StopByCredit, apphost.StopBySuspension} {
				stopped[l.stoppedBefore(by)] = by
			}
			tc.act(t, l)
			l.requireStatus(t, tc.ran)
			for id, by := range stopped {
				if app := l.apps.apps.apps[l.project+"/"+id]; app.Status != apphost.StatusStopped || app.StoppedBy != by || app.StoppedByDeletion {
					t.Errorf("the app stopped by %s is %s, stopped by %q, of the deletion %t", by, app.Status, app.StoppedBy, app.StoppedByDeletion)
				}
			}
		})
	}
}

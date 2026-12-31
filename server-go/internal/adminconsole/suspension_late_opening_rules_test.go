package adminconsole

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// answeredStart answers every start with err; a start that hangs never answers.
type answeredStart struct {
	*server
	err   error
	hangs chan struct{}
}

func (a answeredStart) ResumeApp(context.Context, string, string, string) (*apphost.App, error) {
	if a.hangs != nil {
		<-a.hangs
	}
	return nil, a.err
}

// An app that is not started because somebody else decides about it is no failure, by the click, by the pass and when a
// late stop is undone. It leaves the list, but for a project that is being deleted: that one may come back.
func TestAStartThatIsNotOwedIsNoFailure(t *testing.T) {
	app := SuspendedApp{ProjectID: "p1", AppID: "a1", AppName: "a1"}
	for _, tc := range []struct {
		err  error
		kept bool
	}{{apphost.ErrProjectNotServable, true}, {apphost.ErrStoppedByAnother, false}, {apphost.ErrNothingToStart, false}} {
		for _, late := range []bool{false, true} {
			w := newWorld()
			svc, s := w.boot()
			w.apps["a1"], w.rows["a1"] = apphost.StatusStopped, app
			svc.apps = answeredStart{server: s, err: tc.err}
			result, err := &Result{}, error(nil)
			if late {
				err = svc.startAgain(t.Context(), finishActor, "u1", app)
			} else {
				err = svc.openApp(t.Context(), finishActor, "u1", app, result)
			}
			if _, kept := w.rows["a1"]; err != nil || len(result.AppsFailed)+len(result.AppsRestored) != 0 || kept != tc.kept {
				t.Errorf("%v, late %v: %v, %+v, still on the list %v", tc.err, late, err, result, kept)
			}
		}
	}
}

// A start that never ends, made because a late stop is undone, is given up waiting for: what comes after it goes on.
func TestAStartOfALateStopThatHangsEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		hangs := make(chan struct{})
		svc.apps = answeredStart{server: s, hangs: hangs, err: errors.New("late")}
		began, ended := time.Now(), make(chan error, 1)
		go func() {
			ended <- svc.startAgain(context.Background(), finishActor, "u1", SuspendedApp{ProjectID: "p1", AppID: "a1"})
		}()
		time.Sleep(startLimit + time.Second)
		select {
		case err := <-ended:
			if err == nil {
				t.Error("a start that did not end counts as made")
			}
		default:
			t.Errorf("still waiting after %s", time.Since(began))
		}
		close(hangs)
		synctest.Wait()
	})
}

// A late stop is undone while the account is suspended once more: that is noted, so the pass closes it even if this
// server dies before it has.
func TestALateReopenOnASuspendedAccountIsNoted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, _ := w.boot()
		other, _ := w.boot()
		reopen := func(context.Context) error {
			suspendU1(other)
			w.queue.mu.Lock()
			clear(w.queue.rows) // that suspension was finished meanwhile
			w.queue.mu.Unlock()
			return nil
		}
		noted := false
		stop := func(context.Context) error {
			noted = !w.queue.row(storage.DueAccountClose).due.IsZero()
			return nil
		}
		_ = svc.openAgain(context.Background(), "u1", stop, reopen)
		synctest.Wait()
		if !noted {
			t.Error("closed again without a note")
		}
	})
}

// crashingStop is a step whose stop panics.
type crashingStop struct{ siteStep }

func (crashingStop) Stop(context.Context, string) error { panic("boom") }

// notesCounted counts the notes of a stop.
type notesCounted struct {
	*server
	notes atomic.Int32
}

func (n *notesCounted) NoteStop(ctx context.Context, userID string) error {
	n.notes.Add(1)
	return n.server.NoteStop(ctx, userID)
}

// A stop that crashed is over: it is not noted as under way for ever, which would keep the account in the table.
func TestAStopThatCrashedIsNoLongerUnderWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		counted := &notesCounted{server: s}
		svc.store = counted
		svc.steps = []ServingStep{crashingStop{siteStep{s}}}
		suspendU1(svc)
		synctest.Wait()
		before := counted.notes.Load()
		time.Sleep(time.Hour)
		if after := counted.notes.Load(); after != before {
			t.Fatalf("%d notes in the hour after the crash", after-before)
		}
	})
}

// A project that was not told of the release is named to the admin.
func TestAReleaseThatWasNotHeardIsReported(t *testing.T) {
	w := newWorld()
	svc, _ := w.boot()
	suspendU1(svc)
	svc.SetAnnouncer(&recordingAnnouncer{fail: map[string]error{"p1": errors.New("bus down"), "p2": errors.New("bus down")}})
	result, err := svc.Unsuspend(t.Context(), finishActor, "u1", "ok")
	if err != nil || len(result.ServingFailed) != 2 {
		t.Errorf("%v, %+v, want both projects named", err, result)
	}
}

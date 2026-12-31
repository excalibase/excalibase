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

// ruleStore answers a call of the pass in its own way where one is set.
type ruleStore struct {
	*server
	find   func() error
	apps   func() error
	finish func() error
	note   func(context.Context) error
}

func (r *ruleStore) FindUser(ctx context.Context, id string) (*UserRef, error) {
	if r.find != nil {
		if err := r.find(); err != nil {
			return nil, err
		}
	}
	return r.server.FindUser(ctx, id)
}

func (r *ruleStore) SuspendedApps(ctx context.Context, userID string) ([]SuspendedApp, error) {
	if r.apps != nil {
		if err := r.apps(); err != nil {
			return nil, err
		}
	}
	return r.server.SuspendedApps(ctx, userID)
}

func (r *ruleStore) FinishWork(ctx context.Context, kind, userID, owner string) (bool, time.Time, error) {
	if r.finish != nil {
		if err := r.finish(); err != nil {
			return false, time.Time{}, err
		}
	}
	return r.server.FinishWork(ctx, kind, userID, owner)
}

func (r *ruleStore) NoteStop(ctx context.Context, userID string) error {
	if r.note != nil {
		if err := r.note(ctx); err != nil {
			return err
		}
	}
	return r.server.NoteStop(ctx, userID)
}

// once is the pass looking at the table one time, after the click's own server is taken to be gone.
func once(ctx context.Context, svc *SuspensionService) {
	time.Sleep(FinishQuiet + time.Second)
	svc.FinishUnsettled(ctx)
	synctest.Wait()
}

func (q *memQueue) row(kind string) workRow {
	q.mu.Lock()
	defer q.mu.Unlock()
	if row := q.rows[workKey{kind, "u1"}]; row != nil {
		return *row
	}
	return workRow{}
}

// A finished account whose row must stay a while is given back at once, so a click is not held up by the lease, and it
// is not looked at again before its time.
func TestAFinishedAccountRestsUntilItsRowMayGo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, _ := w.boot()
		suspendU1(svc)
		once(t.Context(), svc)
		if row := w.queue.row(storage.DueAccountClose); row.owner != "" || row.keep.IsZero() || !row.due.Equal(row.keep) {
			t.Errorf("held by %q, due %s, may go %s", row.owner, row.due, row.keep)
		}
	})
}

// A row that could not be removed is tried again later, not at every look.
func TestARowThatCannotBeRemovedIsTriedAgainLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		suspendU1(svc)
		svc.store = &ruleStore{server: s, finish: func() error { return errors.New("no space left on device") }}
		once(t.Context(), svc)
		if row := w.queue.row(storage.DueAccountClose); row.owner != "" || !row.due.After(time.Now()) {
			t.Errorf("held by %q, due %s, now %s", row.owner, row.due, time.Now())
		}
		svc.store = s
		pollFor(svc, time.Hour)
		synctest.Wait()
		if wrong := w.check(); len(wrong) != 0 || w.queue.noted() != 0 {
			t.Errorf("%v, rows %d", wrong, w.queue.noted())
		}
	})
}

// The start failed and the list of what is still owed cannot be read: the release is not over, the app is started later.
func TestAReleaseWhoseListCannotBeReadIsNotOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		releasedUnfinished(w)
		svc, s := w.boot()
		bad := &badStart{server: s, err: apphost.ErrStartFailed, fails: 1}
		svc.apps = bad
		svc.store = &ruleStore{server: s, apps: func() error {
			if len(bad.tries) == 1 {
				return errors.New("away")
			}
			return nil
		}}
		time.Sleep(SettleAfter)
		once(t.Context(), svc)
		if len(bad.tries) != 1 || w.queue.noted() != 1 {
			t.Fatalf("%d tries, rows %d, want one of each", len(bad.tries), w.queue.noted())
		}
		svc.store = s
		pollFor(svc, time.Hour)
		synctest.Wait()
		if wrong := w.check(); len(wrong) != 0 || w.queue.noted() != 0 {
			t.Errorf("%v, rows %d", wrong, w.queue.noted())
		}
	})
}

// The account cannot be read right before the last try is counted: its owners are told all the same, once.
func TestTheOwnersAreToldAlsoWhenTheAccountCouldNotBeReadAtTheLastTry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		suspendU1(svc)
		bad := &badStart{server: s, err: apphost.ErrStartRefused, fails: 1000}
		svc.apps = bad
		failed, told := false, 0
		svc.store = &ruleStore{server: s, find: func() error {
			if len(bad.tries) == maxRefused && !failed {
				failed = true
				return errors.New("away")
			}
			return nil
		}}
		svc.SetNotStarted(func(context.Context, string, string, bool) { told++ })
		releaseU1(svc)
		pollFor(svc, 3*time.Hour)
		synctest.Wait()
		if !failed || told != 1 || w.queue.noted() != 0 {
			t.Errorf("could not be read %v, %d mails, rows %d", failed, told, w.queue.noted())
		}
	})
}

// The last app is given up: the release is over with that try, not half an hour later.
func TestAReleaseEndsWithTheLastTry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		suspendU1(svc)
		bad := &badStart{server: s, err: apphost.ErrStartRefused, fails: 1000}
		svc.apps = bad
		releaseU1(svc)
		for len(bad.tries) < maxRefused {
			pollFor(svc, 10*time.Second)
			synctest.Wait()
		}
		pollFor(svc, time.Minute)
		synctest.Wait()
		if w.queue.noted() != 0 {
			t.Errorf("%d tries, rows %d", len(bad.tries), w.queue.noted())
		}
	})
}

// lateNotes answers the notes made once the stop has landed: written, or hanging until its own time is over.
type lateNotes struct {
	hangs       bool
	landed      atomic.Bool
	noted, late atomic.Int32
}

func (n *lateNotes) note(ctx context.Context) error {
	switch {
	case !n.landed.Load():
		return nil
	case ctx.Err() != nil:
		n.late.Add(1)
		return ctx.Err()
	case n.hangs:
		<-ctx.Done()
		return ctx.Err()
	}
	n.noted.Add(1)
	return nil
}

// A stop that lands after its own limit is still noted, and a note that hangs keeps no late stop from being undone.
func TestALateStopIsNotedAndUndoneWhateverItsNoteDoes(t *testing.T) {
	for name, hangs := range map[string]bool{"noted after its limit": false, "the note hangs": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { aLateStopIsUndone(t, &lateNotes{hangs: hangs}) })
		})
	}
}

func aLateStopIsUndone(t *testing.T, notes *lateNotes) {
	w := newWorld()
	svc, s := w.boot()
	w.hang, w.hung = "p1", make(chan struct{})
	svc.store = &ruleStore{server: s, note: notes.note}
	suspendU1(svc)
	releaseU1(svc)
	notes.landed.Store(true)
	close(w.hung)
	time.Sleep(stopLimit)
	synctest.Wait()
	noted, late := notes.noted.Load(), notes.late.Load()
	if late != 0 || (!notes.hangs && noted == 0) || !w.open["p1"] {
		t.Errorf("noted %d, too late %d, the site serves: %v", noted, late, w.open["p1"])
	}
}

// cutStart is a start under way when its server is told to stop.
type cutStart struct {
	*server
	stop context.CancelFunc
	cut  atomic.Bool
}

func (c *cutStart) ResumeApp(ctx context.Context, projectID, appID, actor string) (*apphost.App, error) {
	c.stop()
	time.Sleep(time.Second)
	if ctx.Err() != nil {
		c.cut.Store(true)
	}
	return c.server.ResumeApp(ctx, projectID, appID, actor)
}

// A start under way is not cut when the server is told to stop: half a rollout would count as a failed try.
func TestAStartUnderWayIsNotCutWhenTheServerStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		releasedUnfinished(w)
		svc, s := w.boot()
		ctx, cancel := context.WithCancel(t.Context())
		start := &cutStart{server: s, stop: cancel}
		svc.apps = start
		once(ctx, svc)
		time.Sleep(time.Minute)
		synctest.Wait()
		if start.cut.Load() || s.status("a1") != apphost.StatusRunning {
			t.Errorf("cut %v, a1 is %s", start.cut.Load(), s.status("a1"))
		}
	})
}

package adminconsole

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// busyPlaces has other released accounts (b...) whose broken app takes ten minutes of an opening place.
type busyPlaces struct{ *lateWorld }

func (b busyPlaces) FindUser(ctx context.Context, id string) (*UserRef, error) {
	if strings.HasPrefix(id, "b") {
		return &UserRef{ID: id}, nil
	}
	return b.lateWorld.FindUser(ctx, id)
}

func (b busyPlaces) SuspendedApps(ctx context.Context, id string) ([]SuspendedApp, error) {
	if strings.HasPrefix(id, "b") {
		return []SuspendedApp{{ProjectID: "p-" + id, AppID: id}}, nil
	}
	return b.lateWorld.SuspendedApps(ctx, id)
}

func (b busyPlaces) ResumeApp(ctx context.Context, projectID, appID, actor string) (*apphost.App, error) {
	if strings.HasPrefix(appID, "b") {
		time.Sleep(10 * time.Minute)
		return nil, apphost.ErrStartFailed
	}
	return b.lateWorld.ResumeApp(ctx, projectID, appID, actor)
}

// A stop that lands after the release is undone at once, also when broken apps of other accounts hold every opening
// place. This is what the reopen from memory is for.
func TestALateStopIsUndoneAtOnceAlsoWhenThePlacesAreTaken(t *testing.T) {
	for _, others := range []int{0, 3} {
		synctest.Test(t, func(t *testing.T) {
			w := newWorld()
			svc, a := w.boot()
			late := &lateWorld{server: a, what: "close site", takes: 3 * time.Minute, then: lives, began: make(chan struct{})}
			all := busyPlaces{late}
			svc.steps, svc.apps, svc.store = []ServingStep{late}, all, all
			go suspendU1(svc)
			<-late.began
			releaseU1(svc)
			for i := range others {
				w.queue.note(storage.DueAccountOpen, "b"+string(rune('0'+i)), 0)
			}
			landed := time.Now().Add(late.takes)
			go pollFor(svc, 2*time.Hour)
			time.Sleep(time.Until(landed) + time.Millisecond)
			synctest.Wait()
			for len(w.check()) != 0 && time.Since(landed) < time.Hour {
				time.Sleep(time.Second)
			}
			waited := time.Since(landed).Round(time.Second)
			t.Logf("%d places taken: closed for %s after the late stop", others, waited)
			if waited > 5*time.Second {
				t.Errorf("a released customer stays closed for %s", waited)
			}
			time.Sleep(3 * time.Hour)
		})
	}
}

// What a start that is refused for good costs in a day: counted as a try, and not counted.
func TestAStartRefusedForGoodEndsAfterThreeTries(t *testing.T) {
	refused := errors.New("the app is larger than the plan allows")
	for name, counted := range map[string]bool{"counted": true, "not counted": false} {
		synctest.Test(t, func(t *testing.T) {
			bad := &badStart{fails: 1 << 30, err: refused}
			if counted {
				bad.err = errors.Join(apphost.ErrStartRefused, refused)
			}
			w := badRelease(t, bad, 24*time.Hour)
			t.Logf("%s: %d starts in a day, rows left %d", name, len(bad.tries), w.queue.noted())
			if counted && (len(bad.tries) != maxRefused || w.queue.noted() != 0) {
				t.Errorf("%d starts, rows left %d", len(bad.tries), w.queue.noted())
			}
		})
	}
}

// stuckOthers has other suspended accounts (h...) whose one app never ends its stop.
type stuckOthers struct {
	*server
	never chan struct{}
}

func (o stuckOthers) FindUser(ctx context.Context, id string) (*UserRef, error) {
	if strings.HasPrefix(id, "h") {
		return &UserRef{ID: id, Suspended: true}, nil
	}
	return o.server.FindUser(ctx, id)
}

func (o stuckOthers) OwnedApps(ctx context.Context, id string) ([]OwnedApp, error) {
	if strings.HasPrefix(id, "h") {
		return []OwnedApp{{ProjectID: "p-" + id, AppID: id, Status: apphost.StatusRunning}}, nil
	}
	return o.server.OwnedApps(ctx, id)
}

func (o stuckOthers) OwnedProjects(ctx context.Context, id string) ([]string, error) {
	if strings.HasPrefix(id, "h") {
		return nil, nil
	}
	return o.server.OwnedProjects(ctx, id)
}

func (o stuckOthers) RecordSuspendedApps(ctx context.Context, id string, apps []SuspendedApp) error {
	if strings.HasPrefix(id, "h") {
		return nil
	}
	return o.server.RecordSuspendedApps(ctx, id, apps)
}

func (o stuckOthers) StopApp(ctx context.Context, projectID, appID string) (*apphost.App, error) {
	if strings.HasPrefix(appID, "h") {
		<-o.never
		return nil, errServerDied
	}
	return o.server.StopApp(ctx, projectID, appID)
}

// Eight suspended accounts whose stop never ends hold every closing place; a half suspension behind them is
// finished as soon as the first of them gives its place back.
func TestEightHangingStopsDoNotKeepAnAbuserOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		first, s := w.boot()
		w.life = 1 // the suspension is saved, then its server dies
		suspendU1(first)
		s.die()
		svc, alive := w.boot()
		all := stuckOthers{alive, make(chan struct{})}
		svc.store, svc.apps = all, all
		for i := range closeAtOnce {
			w.queue.note(storage.DueAccountClose, "h"+string(rune('0'+i)), 0)
		}
		began := time.Now()
		go pollFor(svc, 3*time.Hour)
		for len(w.check()) != 0 && time.Since(began) < 2*time.Hour {
			time.Sleep(time.Second)
		}
		waited := time.Since(began)
		t.Logf("closed after %s", waited)
		if waited > 10*time.Minute {
			t.Errorf("a suspended account stays open for %s behind stops that hang", waited)
		}
		time.Sleep(4 * time.Hour)
		close(all.never)
		time.Sleep(time.Hour)
	})
}

// The database goes away in the middle of a pass, for a moment or for longer than the lease, and comes back. The
// account ends as its standing asks and nothing is left in the table.
func TestADatabaseAwayInTheMiddleOfAPassIsMadeUpFor(t *testing.T) {
	for what, releasing := range map[string]bool{"close site": false, "open site": true} {
		for _, away := range []time.Duration{5 * time.Second, 10 * time.Minute, 3 * time.Hour} {
			synctest.Test(t, func(t *testing.T) {
				databaseAwayInAPass(t, what, releasing, away)
			})
		}
	}
}

func databaseAwayInAPass(t *testing.T, what string, releasing bool, away time.Duration) {
	t.Helper()
	w := newWorld()
	first, s := w.boot()
	if releasing {
		suspendU1(first)
	}
	w.life = 1
	if releasing {
		releaseU1(first)
	} else {
		suspendU1(first)
	}
	s.die()
	svc, db := w.boot()
	late := &lateWorld{server: db, what: what, takes: 2 * time.Second, then: lives, began: make(chan struct{})}
	svc.steps, svc.apps = []ServingStep{late}, late
	go pollFor(svc, 24*time.Hour)
	<-late.began
	db.die()
	time.Sleep(away)
	w.wmu.Lock()
	db.dead = false
	w.wmu.Unlock()
	time.Sleep(25 * time.Hour)
	synctest.Wait()
	if wrong := w.check(); len(wrong) != 0 || w.queue.noted() != 0 {
		t.Errorf("%s, away %s: %v, rows %d", what, away, wrong, w.queue.noted())
	}
}

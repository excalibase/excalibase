package adminconsole

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// after is what becomes of a server once its slow step has landed.
type after string

const (
	lives  after = "lives"
	dies   after = "dies"
	broken after = "lives, but every later step of it fails"
)

// lateWorld makes one step of one server slow: it has begun when the newer clicks come, and lands after takes.
type lateWorld struct {
	*server
	what  string // close site, stop app, open site
	takes time.Duration
	then  after
	began chan struct{}
	seen  bool
	bad   bool
}

var errStepFails = errors.New("the router does not answer")

func (l *lateWorld) Name() string { return "sites" }

// slow is true once, for the step under test.
func (l *lateWorld) slow(what string) bool {
	l.wmu.Lock()
	defer l.wmu.Unlock()
	if l.what != what || l.seen {
		return false
	}
	l.seen = true
	return true
}

func (l *lateWorld) land(do func()) error {
	close(l.began)
	time.Sleep(l.takes)
	err := l.write(do)
	l.wmu.Lock()
	defer l.wmu.Unlock()
	l.dead = l.dead || l.then == dies
	l.bad = l.then == broken
	return err
}

func (l *lateWorld) fails() bool { l.wmu.Lock(); defer l.wmu.Unlock(); return l.bad }

func (l *lateWorld) Stop(ctx context.Context, projectID string) error {
	if l.slow("close site") {
		return l.land(func() { l.open[projectID] = false })
	}
	if l.fails() {
		return errStepFails
	}
	return siteStep{l.server}.Stop(ctx, projectID)
}

func (l *lateWorld) Restore(ctx context.Context, projectID string) error {
	if l.slow("open site") {
		return l.land(func() { l.open[projectID] = true })
	}
	if l.fails() {
		return errStepFails
	}
	return siteStep{l.server}.Restore(ctx, projectID)
}

func (l *lateWorld) StopApp(ctx context.Context, projectID, appID string) (*apphost.App, error) {
	if l.slow("stop app") {
		return &apphost.App{ID: appID}, l.land(func() { l.apps[appID] = apphost.StatusStopped })
	}
	if l.fails() {
		return nil, errStepFails
	}
	return l.server.StopApp(ctx, projectID, appID)
}

func (l *lateWorld) ResumeApp(ctx context.Context, projectID, appID, actor string) (*apphost.App, error) {
	if l.fails() {
		return nil, errStepFails
	}
	return l.server.ResumeApp(ctx, projectID, appID, actor)
}

// Every pair of a step on its way and the clicks that come meanwhile, in both directions. A day later the account is
// what its last click asked for, and nothing is left in the table.
func TestEveryLateStepMeetsEveryNewerClick(t *testing.T) {
	clicks := map[string][]func(*SuspensionService){
		"close site": {releaseU1, suspendU1, releaseU1}, "stop app": {releaseU1, suspendU1, releaseU1}, "open site": {suspendU1, releaseU1, suspendU1},
	}
	for what, newer := range clicks {
		for count := 1; count <= len(newer); count++ {
			for _, then := range []after{lives, dies, broken} {
				lateStepOfEveryLength(t, what, count, newer[:count], then)
			}
		}
	}
}

func lateStepOfEveryLength(t *testing.T, what string, count int, newer []func(*SuspensionService), then after) {
	t.Helper()
	for _, takes := range []time.Duration{time.Minute, 3 * time.Minute, 6 * time.Minute, 9 * time.Minute, 20 * time.Minute} {
		if then == dies && takes > stopLimit && what != "stop app" {
			continue // a step ends with its limit: TestEveryStepEndsWithItsContext
		}
		t.Run(fmt.Sprintf("%s, %d newer clicks, %s, %s", what, count, then, takes), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				lateStepMeetsClicks(t, what, newer, then, takes)
			})
		})
	}
}

func lateStepMeetsClicks(t *testing.T, what string, clicks []func(*SuspensionService), then after, takes time.Duration) {
	t.Helper()
	w := newWorld()
	one, a := w.boot()
	two, _ := w.boot()
	late := &lateWorld{server: a, what: what, takes: takes, then: then, began: make(chan struct{})}
	if what == "open site" {
		suspendU1(two)
	}
	one.steps, one.apps = []ServingStep{late}, late
	if what == "open site" {
		go releaseU1(one)
	} else {
		go suspendU1(one)
	}
	<-late.began
	for _, click := range clicks {
		click(two)
		time.Sleep(10 * time.Second)
	}
	pollFor(two, 24*time.Hour)
	synctest.Wait()
	if wrong := w.check(); len(wrong) != 0 || w.queue.noted() != 0 {
		t.Errorf("a day later: %v, rows %d", wrong, w.queue.noted())
	}
}

// badStart fails the start of a1: as many times as fails says, with err.
type badStart struct {
	*server
	err   error
	fails int
	takes time.Duration
	tries []time.Time
}

func (b *badStart) ResumeApp(ctx context.Context, projectID, appID, actor string) (*apphost.App, error) {
	if appID == "a1" && b.status(appID) != apphost.StatusRunning {
		b.tries = append(b.tries, time.Now())
		if len(b.tries) <= b.fails {
			time.Sleep(b.takes)
			_ = b.write(func() { b.apps[appID] = apphost.StatusFailed })
			return nil, b.err
		}
	}
	return b.server.ResumeApp(ctx, projectID, appID, actor)
}

func badRelease(t *testing.T, bad *badStart, long time.Duration) *world {
	t.Helper()
	w := newWorld()
	svc, s := w.boot()
	suspendU1(svc)
	bad.server, svc.apps = s, bad
	releaseU1(svc)
	pollFor(svc, long)
	synctest.Wait()
	return w
}

// It is tried for a day and then given up; no two tries are closer than the first gap.
func TestAStartThatFailsIsTriedForADay(t *testing.T) {
	for _, takes := range []time.Duration{5 * time.Second, 10 * time.Minute} {
		synctest.Test(t, func(t *testing.T) {
			bad := &badStart{err: fmt.Errorf("start: %w", apphost.ErrStartFailed), fails: 1000, takes: takes}
			w := badRelease(t, bad, 48*time.Hour)
			last := bad.tries[len(bad.tries)-1].Sub(bad.tries[0])
			t.Logf("a start takes %s: %d starts, the last after %s", takes, len(bad.tries), last)
			if last < 24*time.Hour || last > 36*time.Hour || w.queue.noted() != 0 || w.apps["a1"] != apphost.StatusFailed || w.apps["a3"] != apphost.StatusRunning {
				t.Fatalf("%d tries, rows %d, a1 %s, a3 %s", len(bad.tries), w.queue.noted(), w.apps["a1"], w.apps["a3"])
			}
			for i := 1; i < len(bad.tries); i++ {
				if gap := bad.tries[i].Sub(bad.tries[i-1]) - takes; gap < firstGap || gap > lastGap+time.Minute {
					t.Errorf("try %d came %s after the one before had ended", i+1, gap)
				}
			}
		})
	}
}

func TestAStartThatWorksAtTheSecondOrThirdTryRuns(t *testing.T) {
	for fails := 1; fails <= 2; fails++ {
		synctest.Test(t, func(t *testing.T) {
			w := badRelease(t, &badStart{err: apphost.ErrStartFailed, fails: fails}, 24*time.Hour)
			if wrong := w.check(); len(wrong) != 0 || w.queue.noted() != 0 {
				t.Errorf("%d failed starts: %v, rows %d", fails, wrong, w.queue.noted())
			}
		})
	}
}

// Honest: a restore of a day, a cluster away for a day.
func TestLaterAndAClusterAwayAreNoTry(t *testing.T) {
	for _, err := range []error{apphost.ErrProjectNotYet, errors.New("connection refused")} {
		synctest.Test(t, func(t *testing.T) {
			bad := &badStart{err: err, fails: 200}
			w := badRelease(t, bad, 48*time.Hour)
			if wrong := w.check(); len(wrong) != 0 || w.queue.noted() != 0 {
				t.Errorf("%v: %d tries, %v, rows %d", err, len(bad.tries), wrong, w.queue.noted())
			}
		})
	}
}

// A new suspension starts over: its release tries at once again.
func TestANewSuspensionStartsTheCountAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		bad := &badStart{server: s, err: apphost.ErrStartRefused, fails: 5}
		suspendU1(svc)
		svc.apps = bad
		releaseU1(svc)
		pollFor(svc, time.Hour)
		suspendU1(svc)
		releaseU1(svc)
		pollFor(svc, time.Hour)
		if wrong := w.check(); len(wrong) != 0 || len(bad.tries) != 6 {
			t.Errorf("%d tries, %v", len(bad.tries), wrong)
		}
	})
}

// A broken app must not hide a site that did not open: that one is tried without an end.
func TestABrokenAppDoesNotEndTheWaitForASite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		suspendU1(svc)
		w.failOpen = errors.New("the router is away")
		svc.apps = &badStart{server: s, err: apphost.ErrStartFailed, fails: 1000}
		releaseU1(svc)
		pollFor(svc, 40*time.Hour)
		w.failOpen = nil
		pollFor(svc, time.Hour)
		if !w.open["p1"] || !w.open["p2"] || w.queue.noted() != 0 {
			t.Errorf("sites %v, rows %d", w.open, w.queue.noted())
		}
	})
}

// eightBroken: eight released accounts of three broken apps each, whose servers died, and an honest one behind them.
type eightBroken struct {
	*neverStarting
	count map[string]*tried
}

func (b *eightBroken) ResumeApp(_ context.Context, _, id, _ string) (*apphost.App, error) {
	b.mu.Lock()
	first := b.count[id] == nil
	b.mu.Unlock()
	if first {
		time.Sleep(10 * time.Minute) // the first try waits the whole rollout, a later one only looks
	} else {
		time.Sleep(20 * time.Second)
	}
	return nil, apphost.ErrStartFailed
}
func (b *eightBroken) CountFailedStart(_ context.Context, _, _, id string, refused bool) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.count[id] == nil {
		b.count[id] = &tried{}
	}
	return b.count[id].count(refused), nil
}
func (b *eightBroken) SuspendedApps(ctx context.Context, id string) ([]SuspendedApp, error) {
	all, err := b.neverStarting.SuspendedApps(ctx, id)
	b.mu.Lock()
	defer b.mu.Unlock()
	out := []SuspendedApp{}
	for _, app := range all {
		past := b.count[app.AppID]
		if past != nil {
			app.Rest = max(0, time.Until(past.next))
		}
		if past == nil || !past.givenUp {
			out = append(out, app)
		}
	}
	return out, err
}

func TestBrokenAppsLeaveThePlacesToHonestReleases(t *testing.T) {
	for _, at := range []time.Duration{0, 2 * time.Hour, 12 * time.Hour} {
		synctest.Test(t, func(t *testing.T) {
			b := &eightBroken{neverStarting: &neverStarting{fakeSuspensions: newFakeSuspensions(), q: newMemQueue()}, count: map[string]*tried{}}
			svc := NewSuspensionService(b, b, &captureAudit{})
			svc.UseQueue(b.q.as(func() error { return nil }), "one")
			for i := range 8 {
				b.q.note(storage.DueAccountOpen, fmt.Sprintf("b%d", i), 0)
			}
			pollFor(svc, at+time.Second)
			noted := time.Now()
			b.q.note(storage.DueAccountOpen, "honest", 0)
			pollFor(svc, 60*time.Hour) // the eight are given up after a day
			synctest.Wait()
			waited := b.opened.Sub(noted)
			t.Logf("noted %s after the eight: the honest release waited %s, rows left %d", at, waited, b.q.noted())
			if b.opened.IsZero() || b.q.noted() != 0 || (at > 0 && waited > time.Minute) {
				t.Errorf("waited %s, rows left %d", waited, b.q.noted())
			}
		})
	}
}

func TestAnEmptyQueueDoesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, _ := w.boot()
		pollFor(svc, time.Hour)
		if wrong := w.check(); len(wrong) != 0 || w.queue.noted() != 0 {
			t.Errorf("%v, rows %d", wrong, w.queue.noted())
		}
	})
}

// hangingSite answers only when its context ends.
type hangingSite struct{ siteStep }

func (h hangingSite) Restore(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

// A click's opening that hangs ends with its limit, for each project, and is reported; without it nothing bounds when it lands.
func TestAClicksOpeningThatHangsEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		suspendU1(svc)
		svc.steps = []ServingStep{hangingSite{siteStep{s}}}
		ctx, gone := context.WithTimeout(context.Background(), 24*time.Hour)
		defer gone()
		began := time.Now()
		result, err := svc.Unsuspend(ctx, finishActor, "u1", "ok")
		if took := time.Since(began); err != nil || took != 2*stopLimit || len(result.ServingFailed) != 2 {
			t.Errorf("ended after %s: %+v, %v", took, result, err)
		}
	})
}

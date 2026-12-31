package adminconsole

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// releasedUnfinished is an account released by a server that died right after the release was written.
func releasedUnfinished(w *world) {
	svc, s := w.boot()
	suspendU1(svc)
	w.life = 1
	releaseU1(svc)
	s.die()
}

// faultyStore answers one question of the pass wrongly.
type faultyStore struct {
	*server
	listErr error
	crash   bool
	gone    bool
}

func (f *faultyStore) FindUser(ctx context.Context, id string) (*UserRef, error) {
	if f.crash {
		panic("boom")
	}
	if f.gone {
		return nil, nil
	}
	return f.server.FindUser(ctx, id)
}

func TestThePassSurvivesADatabaseThatIsAwayAndACrash(t *testing.T) {
	for name, fault := range map[string]faultyStore{"the list fails": {listErr: errors.New("away")}, "one account crashes": {crash: true}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld()
				releasedUnfinished(w)
				svc, s := w.boot()
				bad := fault
				bad.server = s
				svc.store = &bad
				svc.UseQueue(w.queue.as(func() error { return bad.listErr }), "faulty")
				sweep(svc)
				svc.store = s
				svc.UseQueue(w.queue.as(s.isAlive), "well")
				sweep(svc)
				if wrong := w.check(); len(wrong) != 0 {
					t.Errorf("once the fault is gone: %v", wrong)
				}
			})
		})
	}
}

func TestThePassForgetsADeletedAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		releasedUnfinished(w)
		svc, s := w.boot()
		svc.store = &faultyStore{server: s, gone: true}
		sweep(svc)
		if w.queue.noted() != 0 {
			t.Errorf("still noted: %d", w.queue.noted())
		}
	})
}

// startHook runs something while the pass is starting an app.
type startHook struct {
	*server
	during func()
	once   sync.Once
}

func (h *startHook) ResumeApp(ctx context.Context, projectID, appID, actor string) (*apphost.App, error) {
	app, err := h.server.ResumeApp(ctx, projectID, appID, actor)
	if appID == "a1" {
		h.once.Do(h.during)
	}
	return app, err
}

func TestAnAppItsOwnerPausesWhileThePassStartsItIsStoppedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		releasedUnfinished(w)
		svc, s := w.boot()
		svc.apps = &startHook{server: s, during: func() {
			_ = s.KeepPaused(context.Background(), "p1", "a1", true)
		}}
		sweep(svc)
		if got := s.status("a1"); got != apphost.StatusStopped {
			t.Errorf("a1 = %s, want it stopped as its owner asked", got)
		}
	})
}

func TestAnAccountSuspendedWhileThePassOpensItEndsClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		releasedUnfinished(w)
		svc, s := w.boot()
		admin, _ := w.boot()
		svc.apps = &startHook{server: s, during: func() { suspendU1(admin) }}
		sweep(svc)
		if wrong := w.check(); len(wrong) != 0 || !w.isSuspended("u1") {
			t.Errorf("suspended=%v: %v", w.isSuspended("u1"), wrong)
		}
	})
}

// manyStore has a crowd of unsettled accounts whose lookups never answer until let go.
type manyStore struct {
	*fakeSuspensions
	mu         sync.Mutex
	asked      map[string]int
	now, atMax int
	hold       chan struct{}
}

func releasedAccounts(userIDs ...string) []UnsettledAccount {
	out := []UnsettledAccount{}
	for _, userID := range userIDs {
		out = append(out, UnsettledAccount{UserID: userID})
	}
	return out
}

func (m *manyStore) FindUser(_ context.Context, id string) (*UserRef, error) {
	m.mu.Lock()
	m.asked[id]++
	m.now++
	m.atMax = max(m.atMax, m.now)
	m.mu.Unlock()
	<-m.hold
	m.mu.Lock()
	m.now--
	m.mu.Unlock()
	return nil, errors.New("not now")
}

func TestManyAccountsAreWorkedOnAFewAtATimeAndNoneTwice(t *testing.T) {
	for kind, places := range map[string]int{storage.DueAccountClose: 8, storage.DueAccountOpen: 3} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				workedOnOnce(t, kind, places)
			})
		})
	}
}

func workedOnOnce(t *testing.T, kind string, places int) {
	t.Helper()
	store := &manyStore{fakeSuspensions: newFakeSuspensions(), asked: map[string]int{}, hold: make(chan struct{})}
	queue := newMemQueue()
	const accounts = 300
	for i := range accounts {
		queue.note(kind, fmt.Sprintf("u%d", i), 0)
	}
	svc := NewSuspensionService(store, nil, &captureAudit{})
	svc.UseQueue(queue.as(func() error { return nil }), "one")
	svc.FinishUnsettled(context.Background()) // returns although nothing answers
	svc.FinishUnsettled(context.Background())
	synctest.Wait()
	if store.atMax != places {
		t.Errorf("%d at once, want %d", store.atMax, places)
	}
	close(store.hold)
	for range accounts/places + 1 {
		synctest.Wait()
		svc.FinishUnsettled(context.Background())
	}
	synctest.Wait()
	twice := askedAgain(store.asked)
	if len(store.asked) != accounts || twice != 0 || store.atMax != places {
		t.Errorf("%d of %d accounts asked, %d of them more than once, %d at once", len(store.asked), accounts, twice, store.atMax)
	}
}

// A stop can land long after the release: the account stays noted for as long as it is under way.
func TestAStopThatLandsAfterTheReleaseWasForgottenIsUndoneAfterARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		hangingSuspension(w, svc)
		releaseU1(svc)
		time.Sleep(time.Hour) // the request gave up on the stop long ago
		other, _ := w.boot()
		sweep(other)
		if w.queue.noted() != 1 {
			t.Fatalf("the release has to stay noted while its stop is under way: %d", w.queue.noted())
		}
		w.wmu.Lock()
		w.life = 3 // the stop lands and is noted, then the server dies before it opens the app again
		w.wmu.Unlock()
		close(w.hung)
		synctest.Wait()
		s.die()
		next, _ := w.boot()
		sweep(next)
		if wrong := w.check(); len(wrong) != 0 {
			t.Errorf("after the pass: %v", wrong)
		}
	})
}

// A release is not forgotten while a stop begun before it may still be on its way.
func TestAReleaseIsNotForgottenWhileAStopMayStillLand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		hangingSuspension(w, svc)
		releaseU1(svc)
		time.Sleep(3 * time.Minute)
		other, _ := w.boot()
		other.FinishUnsettled(context.Background())
		synctest.Wait()
		s.die()
		close(w.hung)
		synctest.Wait()
		w.wmu.Lock()
		w.apps["a1"] = apphost.StatusStopped // the pods the dead server had asked away are gone only now
		w.wmu.Unlock()
		next, _ := w.boot()
		sweep(next)
		if wrong := w.check(); len(wrong) != 0 {
			t.Errorf("after the pass: %v", wrong)
		}
	})
}

// resumeCounter counts the starts of one app.
type resumeCounter struct {
	*server
	starts int
}

func (c *resumeCounter) ResumeApp(ctx context.Context, projectID, appID, actor string) (*apphost.App, error) {
	app, err := c.server.ResumeApp(ctx, projectID, appID, actor)
	if appID == "a1" && !errors.Is(err, apphost.ErrStoppedByAnother) {
		c.starts++ // asked, and not refused under the app's lease
	}
	return app, err
}

func TestALateStopDoesNotEvenStartAnAppItsOwnerPaused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		counter := &resumeCounter{server: s}
		svc.apps = counter
		w.hang, w.hung = "p1", make(chan struct{})
		go suspendU1(svc)
		synctest.Wait()
		releaseU1(svc)
		ownerPauses(w, s, "a1")
		before := counter.starts
		close(w.hung)
		synctest.Wait()
		if counter.starts != before {
			t.Errorf("a1 was started %d more times after its owner paused it", counter.starts-before)
		}
	})
}

func askedAgain(asked map[string]int) (again int) {
	for _, times := range asked {
		if times != 1 {
			again++
		}
	}
	return again
}

// The click is in the audit log once. The pass repeats its stops and adds no line, so staff reads no suspension nobody made.
func TestThePassAddsNoAuditLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, _ := w.boot()
		lines := &captureAudit{}
		svc.audit = lines
		suspendU1(svc)
		pollFor(svc, time.Hour)
		synctest.Wait()
		if len(lines.entries) != 1 || w.queue.noted() != 0 {
			t.Errorf("%d audit lines for one click, rows %d", len(lines.entries), w.queue.noted())
		}
	})
}

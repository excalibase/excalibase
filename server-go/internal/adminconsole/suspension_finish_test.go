package adminconsole

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var errServerDied = errors.New("the server died")

// world is what outlives a server: the database and the cluster. It keeps the rules of the real tables.
type world struct {
	*fakeSuspensions
	wmu   sync.Mutex
	apps  map[string]string // app id -> status
	open  map[string]bool   // project id -> its site serves
	queue *memQueue
	rows  map[string]SuspendedApp
	kept  map[string]bool
	tried map[string]*tried
	// life is how many writes the running server still makes before it dies; negative is for ever.
	life int
	// hang holds back the pods of one app's stop until released.
	hang     string
	hung     chan struct{}
	failOpen error
	booted   int
}

// tried is what the table keeps of an app's failed starts.
type tried struct {
	failed, refused int
	next            time.Time
	givenUp         bool
}

func (t *tried) count(refused bool) bool {
	t.failed++
	if refused {
		t.refused++
	}
	rest, owed := NextStart(t.failed, t.refused)
	t.next, t.givenUp = time.Now().Add(rest), !owed
	return t.givenUp
}

func newWorld() *world {
	w := &world{fakeSuspensions: newFakeSuspensions(), apps: map[string]string{"a1": apphost.StatusRunning, "a2": apphost.StatusStopped, "a3": apphost.StatusRunning},
		open: map[string]bool{"p1": true, "p2": true}, queue: newMemQueue(), rows: map[string]SuspendedApp{}, kept: map[string]bool{}, tried: map[string]*tried{}, life: -1}
	w.users["u1"] = &UserRef{ID: "u1", Email: "a@b.test", Role: "user", Active: true}
	return w
}

var appProject = map[string]string{"a1": "p1", "a2": "p1", "a3": "p2"}

// server is one process on the world; once dead nothing it does lands.
type server struct {
	*world
	dead bool
}

func (s *server) alive() error {
	if s.dead || s.life == 0 {
		s.dead = true
		return errServerDied
	}
	if s.life > 0 {
		s.life--
	}
	return nil
}

// die is the server going away: nothing it does from here on lands.
func (s *server) die() {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.dead = true
}

func (s *server) write(do func()) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if err := s.alive(); err != nil {
		return err
	}
	do()
	return nil
}

func (s *server) FindUser(ctx context.Context, id string) (*UserRef, error) {
	s.wmu.Lock()
	dead := s.dead
	s.wmu.Unlock()
	if dead {
		return nil, errServerDied
	}
	return s.fakeSuspensions.FindUser(ctx, id)
}

func (s *server) OwnedApps(context.Context, string) ([]OwnedApp, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	out := []OwnedApp{}
	for _, id := range []string{"a1", "a2", "a3"} {
		out = append(out, OwnedApp{ProjectID: appProject[id], AppID: id, Name: id, Status: s.apps[id], Replicas: 1})
	}
	return out, nil
}

func (s *server) OwnedProjects(context.Context, string) ([]string, error) {
	return []string{"p1", "p2"}, nil
}

func (s *server) Suspend(ctx context.Context, sus Suspension, _ []SuspendedApp) error {
	var err error
	if werr := s.write(func() {
		err = s.fakeSuspensions.Suspend(ctx, sus, nil)
		s.queue.note(storage.DueAccountClose, sus.UserID, FinishQuiet)
		clear(s.tried)
		for id := range s.kept {
			delete(s.rows, id)
			delete(s.kept, id)
		}
	}); werr != nil {
		return werr
	}
	return err
}

func (s *server) Unsuspend(ctx context.Context, userID string) error {
	var err error
	if werr := s.write(func() {
		err = s.fakeSuspensions.Unsuspend(ctx, userID)
		clear(s.tried)
		s.queue.note(storage.DueAccountOpen, userID, FinishQuiet)
	}); werr != nil {
		return werr
	}
	return err
}

func (s *server) RecordSuspendedApps(_ context.Context, userID string, apps []SuspendedApp) error {
	return s.write(func() {
		for _, app := range apps {
			if s.apps[app.AppID] != apphost.StatusRunning || s.fakeSuspensions.suspended[userID] {
				s.rows[app.AppID] = app
			}
		}
	})
}

func (s *server) SuspendedApps(context.Context, string) ([]SuspendedApp, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if s.dead {
		return nil, errServerDied
	}
	out := []SuspendedApp{}
	for _, id := range []string{"a1", "a2", "a3"} {
		app, ok := s.rows[id]
		past := s.tried[id]
		if past != nil {
			app.Rest = max(0, time.Until(past.next))
			app.Failed, app.Refused = past.failed, past.refused
		}
		if ok && (past == nil || !past.givenUp) {
			out = append(out, app)
		}
	}
	return out, nil
}

func (s *server) ForgetSuspendedApp(_ context.Context, userID, _, appID string) error {
	return s.write(func() {
		keep, noted := s.queue.opening(userID)
		if (!noted || !keep.After(time.Now())) && !s.fakeSuspensions.suspended[userID] {
			delete(s.rows, appID)
		}
	})
}

func (s *server) NoteStop(_ context.Context, userID string) error {
	return s.write(func() {
		if !s.fakeSuspensions.isSuspended(userID) {
			s.queue.note(storage.DueAccountOpen, userID, FinishQuiet)
		}
	})
}

func (s *server) NoteOpening(_ context.Context, userID string) error {
	return s.write(func() {
		if s.fakeSuspensions.isSuspended(userID) {
			s.queue.note(storage.DueAccountClose, userID, FinishQuiet)
		}
	})
}

func (s *server) CountFailedStart(_ context.Context, userID, _, appID string, refused bool) (givenUp bool, err error) {
	err = s.write(func() {
		if !s.fakeSuspensions.isSuspended(userID) {
			if s.tried[appID] == nil {
				s.tried[appID] = &tried{}
			}
			givenUp = s.tried[appID].count(refused)
		}
	})
	return givenUp, err
}

func (s *server) HandOver(_ context.Context, userID string) error {
	return s.write(func() {
		kind := storage.DueAccountOpen
		if s.fakeSuspensions.isSuspended(userID) {
			kind = storage.DueAccountClose
		}
		s.queue.note(kind, userID, 0)
	})
}

func (s *server) FinishWork(_ context.Context, kind, userID, owner string) (done bool, again time.Time, err error) {
	err = s.write(func() {
		done, again = s.queue.finish(kind, userID, owner)
		if done && kind == storage.DueAccountOpen && !s.fakeSuspensions.isSuspended(userID) {
			for id := range s.rows {
				if past := s.tried[id]; past == nil || !past.givenUp {
					delete(s.rows, id)
					delete(s.kept, id)
				}
			}
		}
	})
	return done, again, err
}

func (s *server) isAlive() error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if s.dead {
		return errServerDied
	}
	return nil
}

// KeepPaused is the owner's pause: it waits for a start under way, then the app is stopped and named theirs.
func (s *server) KeepPaused(_ context.Context, _, appID string, paused bool) error {
	return s.write(func() {
		if s.fakeSuspensions.suspended["u1"] {
			return
		}
		s.kept[appID] = paused
		if paused {
			s.apps[appID] = apphost.StatusStopped
		}
	})
}

// StopApp is the lifecycle: the app reads PAUSING while its pods go.
func (s *server) StopApp(_ context.Context, _, appID string) (*apphost.App, error) {
	if s.status(appID) == apphost.StatusStopped {
		return &apphost.App{ID: appID}, nil
	}
	if err := s.write(func() { s.apps[appID] = apphost.StatusPausing }); err != nil {
		return nil, err
	}
	s.wmu.Lock()
	hang := s.hang == appID
	if hang {
		s.hang = ""
	}
	s.wmu.Unlock()
	if hang {
		<-s.hung
	}
	return &apphost.App{ID: appID}, s.write(func() { s.apps[appID] = apphost.StatusStopped })
}

func (s *server) status(appID string) string {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.apps[appID]
}

func (s *server) ResumeApp(_ context.Context, _, appID, _ string) (*apphost.App, error) {
	switch s.status(appID) {
	case apphost.StatusPausing:
		return nil, apphost.ErrAppStatusConflict
	case "":
		return nil, apphost.ErrAppNotFound
	case apphost.StatusStopped:
		s.wmu.Lock()
		kept := s.kept[appID]
		s.wmu.Unlock()
		if kept {
			return nil, apphost.ErrStoppedByAnother
		}
	}
	if s.fakeSuspensions.isSuspended("u1") {
		return nil, errors.New("the account is suspended")
	}
	return &apphost.App{ID: appID}, s.write(func() { s.apps[appID] = apphost.StatusRunning })
}

type siteStep struct{ s *server }

func (siteStep) Name() string { return "sites" }
func (st siteStep) Stop(_ context.Context, projectID string) error {
	st.s.wmu.Lock()
	hang := st.s.hang == projectID
	if hang {
		st.s.hang = ""
	}
	st.s.wmu.Unlock()
	if hang {
		<-st.s.hung
	}
	return st.s.write(func() { st.s.open[projectID] = false })
}
func (st siteStep) Restore(_ context.Context, projectID string) error {
	if st.s.failOpen != nil {
		return st.s.failOpen
	}
	if st.s.fakeSuspensions.isSuspended("u1") {
		return nil
	}
	return st.s.write(func() { st.s.open[projectID] = true })
}

func (f *fakeSuspensions) isSuspended(userID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.suspended[userID]
}

func (w *world) boot() (*SuspensionService, *server) {
	w.wmu.Lock()
	w.life = -1
	w.wmu.Unlock()
	s := &server{world: w}
	svc := NewSuspensionService(s, s, &captureAudit{})
	svc.AddServingSteps(siteStep{s})
	w.booted++
	svc.UseQueue(w.queue.as(s.isAlive), fmt.Sprint("server-", w.booted))
	return svc, s
}

var finishActor = Actor{ID: "admin"}

func suspendU1(svc *SuspensionService) {
	_, _ = svc.Suspend(context.Background(), finishActor, "u1", Reason{Text: "abuse", Code: ReasonProxyVPN})
}

func releaseU1(svc *SuspensionService) {
	_, _ = svc.Unsuspend(context.Background(), finishActor, "u1", "ok")
}

// sweep is the regular pass over an hour of the platform's clock.
func sweep(svc *SuspensionService) {
	finisher, ok := any(svc).(interface{ FinishUnsettled(context.Context) })
	for range 12 {
		time.Sleep(5 * time.Minute)
		if ok {
			finisher.FinishUnsettled(context.Background())
		}
		synctest.Wait()
	}
}

func ownerPauses(w *world, s *server, appID string) {
	if keeper, ok := any(s).(interface {
		KeepPaused(context.Context, string, string, bool) error
	}); ok {
		_ = keeper.KeepPaused(context.Background(), appProject[appID], appID, true)
	}
	w.wmu.Lock()
	defer w.wmu.Unlock()
	w.apps[appID] = apphost.StatusStopped
}

// check returns what is wrong with the world for the account's standing.
func (w *world) check() []string {
	w.wmu.Lock()
	defer w.wmu.Unlock()
	suspended := w.fakeSuspensions.isSuspended("u1")
	wrong := []string{}
	for _, project := range []string{"p1", "p2"} {
		if w.open[project] == suspended {
			wrong = append(wrong, fmt.Sprintf("suspended=%v, site of %s serves=%v", suspended, project, w.open[project]))
		}
	}
	for _, app := range []string{"a1", "a3"} {
		want := apphost.StatusRunning
		if suspended || w.kept[app] {
			want = apphost.StatusStopped
		}
		if w.apps[app] != want {
			wrong = append(wrong, fmt.Sprintf("suspended=%v, %s is %s", suspended, app, w.apps[app]))
		}
	}
	if w.apps["a2"] != apphost.StatusStopped {
		wrong = append(wrong, "the app its owner had paused is "+w.apps["a2"])
	}
	return wrong
}

// A server that dies after any write of a suspension leaves it to the pass, with no click.
func TestAHalfSuspensionIsFinishedWhereverTheServerDied(t *testing.T) {
	for dies := 1; dies <= 24; dies++ {
		t.Run(fmt.Sprintf("after write %d", dies), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld()
				svc, s := w.boot()
				w.life = dies
				suspendU1(svc)
				s.die()
				next, _ := w.boot()
				sweep(next)
				if wrong := w.check(); len(wrong) != 0 {
					t.Errorf("after the pass: %v", wrong)
				}
			})
		})
	}
}

func TestAHalfReleaseIsFinishedWhereverTheServerDied(t *testing.T) {
	for dies := 1; dies <= 24; dies++ {
		t.Run(fmt.Sprintf("after write %d", dies), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld()
				svc, s := w.boot()
				suspendU1(svc)
				w.life = dies
				releaseU1(svc)
				s.die()
				next, _ := w.boot()
				sweep(next)
				if wrong := w.check(); len(wrong) != 0 {
					t.Errorf("after the pass: %v", wrong)
				}
			})
		})
	}
}

// hangingSuspension starts a suspension whose stop of a1 does not end.
func hangingSuspension(w *world, svc *SuspensionService) {
	w.hang, w.hung = "a1", make(chan struct{})
	go suspendU1(svc)
	synctest.Wait()
}

func TestAReleasedAccountIsOpenedAfterARestartDuringAHangingStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		hangingSuspension(w, svc)
		releaseU1(svc)
		s.die()
		close(w.hung)
		synctest.Wait()
		next, _ := w.boot()
		sweep(next)
		if wrong := w.check(); len(wrong) != 0 {
			t.Errorf("after the pass: %v", wrong)
		}
	})
}

func TestSuspendReleaseSuspendWithAHangingStopAndARestartEndsSuspended(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		suspendU1(svc)
		releaseU1(svc)
		hangingSuspension(w, svc)
		s.die()
		close(w.hung)
		synctest.Wait()
		next, _ := w.boot()
		sweep(next)
		if wrong := w.check(); len(wrong) != 0 {
			t.Errorf("after the pass: %v", wrong)
		}
	})
}

// What a stop closes after the release is opened again, also when the server restarts right after it landed.
func TestWhatAStopClosesAfterASecondReleaseIsOpenedAfterARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		suspendU1(svc)
		releaseU1(svc)
		hangingSuspension(w, svc)
		releaseU1(svc)
		time.Sleep(time.Hour) // the hang outlasts every limit
		s.die()
		w.wmu.Lock()
		w.apps["a1"] = apphost.StatusStopped // the pods went after the server was gone
		w.wmu.Unlock()
		next, _ := w.boot()
		sweep(next)
		close(w.hung)
		synctest.Wait()
		if wrong := w.check(); len(wrong) != 0 {
			t.Errorf("after the pass: %v", wrong)
		}
	})
}

func TestAnAppItsOwnerPausesAfterTheReleaseStaysPaused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		w.hang, w.hung = "p1", make(chan struct{})
		go suspendU1(svc)
		synctest.Wait()
		releaseU1(svc)
		ownerPauses(w, s, "a1")
		close(w.hung) // the late stop of the site lands and is undone
		synctest.Wait()
		sweep(svc)
		if got := s.status("a1"); got != apphost.StatusStopped {
			t.Errorf("a1 = %s, want it paused as its owner left it", got)
		}
		suspendU1(svc)
		releaseU1(svc)
		sweep(svc)
		if got := s.status("a1"); got != apphost.StatusStopped {
			t.Errorf("after another suspension and release a1 = %s, want paused", got)
		}
	})
}

func TestAnAppItsOwnerDeletedDoesNotKeepTheAccountUnsettled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		suspendU1(svc)
		w.life = 2
		releaseU1(svc)
		s.die()
		delete(w.apps, "a3")
		next, _ := w.boot()
		sweep(next)
		if w.queue.noted() != 0 {
			t.Errorf("still unsettled: %d", w.queue.noted())
		}
	})
}

func TestARestoreThatFailsIsTriedAgainUntilItWorks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, _ := w.boot()
		suspendU1(svc)
		w.failOpen = errors.New("the database is full")
		releaseU1(svc)
		sweep(svc)
		if w.queue.noted() == 0 {
			t.Fatal("settled although a site could not be opened")
		}
		w.failOpen = nil
		sweep(svc)
		if wrong := w.check(); len(wrong) != 0 {
			t.Errorf("after the pass: %v", wrong)
		}
	})
}

type hangingRestore struct{ siteStep }

func (hangingRestore) Restore(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestAHangingRestoreDoesNotHoldThePassForEver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		suspendU1(svc)
		w.life = 1
		releaseU1(svc)
		s.die()
		next, ns := w.boot()
		next.steps = []ServingStep{hangingRestore{siteStep{ns}}}
		sweep(next)
		time.Sleep(time.Hour) // lets the last restore run out of time
		if ns.status("a1") != apphost.StatusRunning || ns.status("a3") != apphost.StatusRunning {
			t.Error("the apps did not start behind a restore that hangs")
		}
	})
}

func TestTwoServersRunningThePassAndAReleaseMeanwhileAgree(t *testing.T) {
	for _, release := range []bool{false, true} {
		t.Run(fmt.Sprintf("released meanwhile %v", release), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld()
				svc, s := w.boot()
				w.life = 3
				suspendU1(svc)
				s.die()
				one, _ := w.boot()
				two, _ := w.boot()
				done := make(chan struct{})
				go func() { sweep(two); close(done) }()
				if release {
					time.Sleep(5 * time.Minute)
					releaseU1(one)
				}
				time.Sleep(3 * time.Hour)
				<-done
				sweep(one)
				if wrong := w.check(); len(wrong) != 0 {
					t.Errorf("after both passes: %v", wrong)
				}
			})
		})
	}
}

// 200 rounds of suspensions and releases, each with a restart in the middle and sometimes a stop that hangs.
func TestRandomRoundsWithARestartLeaveNobodyStoppedAndNobodyOpen(t *testing.T) {
	bad := []string{}
	for round := range 200 {
		synctest.Test(t, func(t *testing.T) {
			random := rand.New(rand.NewPCG(uint64(round), 1441))
			w := newWorld()
			svc, s := w.boot()
			actions := []func(*SuspensionService){suspendU1, releaseU1}
			w.life = 1 + random.IntN(40)
			hangs := random.IntN(2) == 0
			if hangs {
				w.hang, w.hung = []string{"a1", "a3"}[random.IntN(2)], make(chan struct{})
			}
			for range 1 + random.IntN(4) {
				go actions[random.IntN(2)](svc)
				synctest.Wait()
			}
			s.die()
			if hangs {
				close(w.hung)
			}
			time.Sleep(8 * time.Hour)
			synctest.Wait()
			next, _ := w.boot()
			sweep(next)
			if wrong := w.check(); len(wrong) != 0 && !slices.Contains(bad, wrong[0]) {
				bad = append(bad, fmt.Sprintf("round %d: %v", round, wrong))
			}
		})
	}
	if len(bad) != 0 {
		t.Errorf("%d kinds of wrong end, first: %v", len(bad), bad[0])
	}
}

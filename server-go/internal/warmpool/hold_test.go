package warmpool

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// memHolds is the hold table in memory.
type memHolds struct {
	mu      sync.Mutex
	owners  map[string]map[string]time.Time
	puts    int
	putErr  error
	heldErr error
}

func newMemHolds() *memHolds { return &memHolds{owners: map[string]map[string]time.Time{}} }

func (m *memHolds) PutServerlessHold(_ context.Context, projectID, owner string, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.putErr != nil {
		return m.putErr
	}
	m.puts++
	if m.owners[projectID] == nil {
		m.owners[projectID] = map[string]time.Time{}
	}
	m.owners[projectID][owner] = time.Now().Add(ttl)
	return nil
}

func (m *memHolds) DeleteServerlessHold(_ context.Context, projectID, owner string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.owners[projectID], owner)
	return nil
}

func (m *memHolds) ServerlessHeld(_ context.Context, projectID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.heldErr != nil {
		return false, m.heldErr
	}
	for _, until := range m.owners[projectID] {
		if time.Now().Before(until) {
			return true, nil
		}
	}
	return false, nil
}

func (m *memHolds) putCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.puts
}

func TestSleepRefusesAHeldDatabaseUnderTheLease(t *testing.T) {
	for name, sleep := range map[string]func(*Pool, context.Context, Database) error{"warm": (*Pool).SleepWarm, "cold": (*Pool).SleepCold} {
		t.Run(name, func(t *testing.T) {
			w := newPoolWorld(t, awakeSteps())
			holds := newMemHolds()
			w.pool.cfg.Held = func(ctx context.Context, projectID string) (bool, error) {
				if w.leases.taken == w.leases.released {
					t.Error("the hold was read without the disk's lease")
				}
				return holds.ServerlessHeld(ctx, projectID)
			}
			_ = holds.PutServerlessHold(context.Background(), "abc", "backup", time.Minute)
			if err := sleep(w.pool, context.Background(), testDatabase()); !errors.Is(err, ErrHeld) {
				t.Fatalf("got %v, want ErrHeld", err)
			}
			if got := w.actions(); len(got) != 0 {
				t.Fatalf("a held database was touched: %v", got)
			}
			// Released, the same sleep goes through.
			_ = holds.DeleteServerlessHold(context.Background(), "abc", "backup")
			if err := sleep(w.pool, context.Background(), testDatabase()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A hold that cannot be read is not "no hold".
func TestSleepFailsClosedWhenTheHoldCannotBeRead(t *testing.T) {
	w := newPoolWorld(t, awakeSteps())
	holds := newMemHolds()
	holds.heldErr = errors.New("store down")
	w.pool.cfg.Held = holds.ServerlessHeld
	if err := w.pool.SleepWarm(context.Background(), testDatabase()); err == nil {
		t.Fatal("slept without knowing whether the database is held")
	}
	if got := w.actions(); len(got) != 0 {
		t.Fatalf("touched: %v", got)
	}
}

func TestKeepAwakeWakesASleeperAndLeavesAnAwakeDatabase(t *testing.T) {
	sleeping := newPoolWorld(t, warmSteps())
	woke, err := sleeping.pool.KeepAwake(context.Background(), testDatabase())
	if err != nil || !woke || sleeping.steps.fenced {
		t.Fatalf("woke %v, err %v, fenced %v", woke, err, sleeping.steps.fenced)
	}
	if len(sleeping.woken) != 0 {
		t.Fatalf("the holder restarts the watchers itself, AfterWake ran: %v", sleeping.woken)
	}
	if sleeping.leases.released != 1 {
		t.Fatalf("lease not released: %d", sleeping.leases.released)
	}
	awake := newPoolWorld(t, awakeSteps())
	woke, err = awake.pool.KeepAwake(context.Background(), testDatabase())
	if err != nil || woke || len(awake.actions()) != 0 || awake.leases.released != 1 {
		t.Fatalf("woke %v, err %v, actions %v", woke, err, awake.actions())
	}
}

// oneLease refuses a second holder, as the store does.
type oneLease struct {
	mu    sync.Mutex
	held  bool
	token int64
}

func (l *oneLease) Take(_ context.Context, disk DiskID, holder string) (Lease, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held {
		return Lease{}, storage.ErrWarmDiskLeased
	}
	l.held = true
	l.token++
	return Lease{Disk: disk, Holder: holder, Token: l.token}, nil
}
func (l *oneLease) Renew(context.Context, Lease) error { return nil }
func (l *oneLease) Release(context.Context, Lease) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held = false
	return nil
}

type noRecord struct{}

func (noRecord) Step(context.Context, StepRecord) {}

type holdWorld struct {
	steps  *fakeSteps
	pool   *Pool
	holds  *memHolds
	keeper *Keeper
	woken  []string
}

func newHoldWorld(t *testing.T, steps *fakeSteps, serverless bool) *holdWorld {
	t.Helper()
	w := newPoolWorld(t, steps)
	holds := newMemHolds()
	w.pool.cfg.Leases = &oneLease{}
	// A sleep and a hold run side by side here: the clock and the recorder must be safe to share.
	w.pool.cfg.Now, w.pool.cfg.Record = time.Now, noRecord{}
	w.pool.cfg.Held = holds.ServerlessHeld
	cluster := sourceCluster("abc", serverless, nil)
	cluster.SetName(testCluster)
	clusters := clusterMap{testNamespace + "/" + testCluster: cluster}
	h := &holdWorld{steps: steps, pool: w.pool, holds: holds}
	keeper, err := NewKeeper(KeeperConfig{
		Holds: holds, Pool: w.pool, Clusters: clusters, TTL: 60 * time.Millisecond, Wait: time.Second, Poll: time.Millisecond,
		Woken: func(_ context.Context, db Database) error { h.woken = append(h.woken, db.ProjectID); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	h.keeper = keeper
	return h
}

func (h *holdWorld) hold(t *testing.T) (func(), bool) {
	t.Helper()
	release, woke, err := h.keeper.Hold(context.Background(), testNamespace, testCluster, "abc", "backup")
	if err != nil {
		t.Fatal(err)
	}
	return release, woke
}

func (h *holdWorld) held(t *testing.T) bool {
	t.Helper()
	held, err := h.holds.ServerlessHeld(context.Background(), "abc")
	if err != nil {
		t.Fatal(err)
	}
	return held
}

// Order 1: the hold is taken first; the sleep that comes after it is refused.
func TestAHoldTakenFirstStopsTheSleep(t *testing.T) {
	h := newHoldWorld(t, awakeSteps(), true)
	release, woke := h.hold(t)
	if woke {
		t.Fatal("an awake database was woken")
	}
	if err := h.pool.SleepWarm(context.Background(), testDatabase()); !errors.Is(err, ErrHeld) {
		t.Fatalf("got %v", err)
	}
	release()
	if h.held(t) {
		t.Fatal("the hold outlived its release")
	}
	if err := h.pool.SleepWarm(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
}

// Order 2: the sleep passed its hold check before the hold was written and
// fences afterwards. The holder waits for the sleep's lease, then wakes.
func TestAHoldTakenDuringASleepWakesAfterIt(t *testing.T) {
	steps := awakeSteps()
	h := newHoldWorld(t, steps, true)
	paused, resume := make(chan struct{}), make(chan struct{})
	h.pool.cfg.Steps = &pausingSteps{fakeSteps: steps, paused: paused, resume: resume}
	slept := make(chan error, 1)
	go func() { slept <- h.pool.SleepWarm(context.Background(), testDatabase()) }()
	<-paused
	got := make(chan bool, 1)
	go func() {
		release, woke, err := h.keeper.Hold(context.Background(), testNamespace, testCluster, "abc", "backup")
		if err != nil {
			t.Error(err)
		} else {
			defer release()
		}
		got <- woke
	}()
	// The holder must not decide "awake" while the sleep holds the disk.
	select {
	case <-got:
		t.Fatal("the hold was given while a sleep was under way")
	case <-time.After(30 * time.Millisecond):
	}
	close(resume)
	if err := <-slept; err != nil {
		t.Fatal(err)
	}
	if woke := <-got; !woke {
		t.Fatal("the holder did not wake the database the sleep fenced")
	}
	if steps.fenced {
		t.Fatal("still fenced under a hold")
	}
	if !slices.Contains(h.woken, "abc") {
		t.Fatalf("the wake was not recorded: %v", h.woken)
	}
}

// pausingSteps stops inside the sleep, after the hold check and before the fence.
type pausingSteps struct {
	*fakeSteps
	paused, resume chan struct{}
	once           sync.Once
}

func (p *pausingSteps) StopReplication(ctx context.Context, namespace, projectID string) error {
	p.once.Do(func() {
		close(p.paused)
		<-p.resume
	})
	return p.fakeSteps.StopReplication(ctx, namespace, projectID)
}

func TestAHoldIsRenewedUntilReleased(t *testing.T) {
	h := newHoldWorld(t, awakeSteps(), true)
	release, _ := h.hold(t)
	time.Sleep(200 * time.Millisecond)
	if !h.held(t) {
		t.Fatal("the hold lapsed under its operation")
	}
	release()
	puts := h.holds.putCount()
	time.Sleep(100 * time.Millisecond)
	if h.holds.putCount() != puts || h.held(t) {
		t.Fatal("the renewal outlived the release")
	}
}

func TestAHoldOnAnAlwaysOnDatabaseTouchesNothing(t *testing.T) {
	h := newHoldWorld(t, awakeSteps(), false)
	release, woke := h.hold(t)
	defer release()
	if woke || h.holds.putCount() != 0 {
		t.Fatalf("woke %v, puts %d", woke, h.holds.putCount())
	}
}

func TestAHoldThatCannotWakeGivesTheHoldBack(t *testing.T) {
	steps := warmSteps()
	steps.neverApply = true
	h := newHoldWorld(t, steps, true)
	if _, _, err := h.keeper.Hold(context.Background(), testNamespace, testCluster, "abc", "backup"); err == nil {
		t.Fatal("held a database that did not wake")
	}
	if h.held(t) {
		t.Fatal("a failed hold stayed")
	}
}

// The wait bounds the wait for another holder of the disk, never a wake that
// has started: one cut off after the fence lifted would leave the database with
// its backups suspended.
func TestAStartedWakeIsFinishedPastTheWait(t *testing.T) {
	steps := warmSteps()
	h := newHoldWorld(t, steps, true)
	h.keeper.cfg.Wait = 20 * time.Millisecond
	h.pool.cfg.Steps = &slowReady{fakeSteps: steps, until: time.Now().Add(150 * time.Millisecond)}
	release, woke := h.hold(t)
	defer release()
	if !woke || steps.fenced || steps.suspended {
		t.Fatalf("woke %v, fenced %v, backups suspended %v", woke, steps.fenced, steps.suspended)
	}
}

// slowReady serves only after until.
type slowReady struct {
	*fakeSteps
	until time.Time
}

func (s *slowReady) Pod(ctx context.Context, namespace, pod string) (PodState, error) {
	state, err := s.fakeSteps.Pod(ctx, namespace, pod)
	if !s.fenced && time.Now().Before(s.until) {
		state.Ready = false
	}
	return state, err
}

// A holder that had to wait for the disk reports a change: what held it may
// have stopped the watchers.
func TestAHoldThatWaitedForTheDiskReportsAChange(t *testing.T) {
	h := newHoldWorld(t, awakeSteps(), true)
	leases := &oneLease{}
	h.pool.cfg.Leases = leases
	other, err := leases.Take(context.Background(), testDatabase().Disk(), "another")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		_ = leases.Release(context.Background(), other)
	}()
	release, changed := h.hold(t)
	defer release()
	if !changed {
		t.Fatal("the holder waited for the disk and reported no change")
	}
}

func TestTwoHoldsOfOneOperationAreSeparate(t *testing.T) {
	h := newHoldWorld(t, awakeSteps(), true)
	first, _ := h.hold(t)
	second, _ := h.hold(t)
	first()
	if !h.held(t) {
		t.Fatal("one holder's release ended the other's hold")
	}
	second()
	if h.held(t) {
		t.Fatal("still held")
	}
}

func TestAHoldDoesNotWakeAProjectThatIsNotActive(t *testing.T) {
	for name, fail := range map[string]func(*poolWorld){
		"paused or deleting": func(w *poolWorld) { w.paused = true },
		"status unreadable":  func(w *poolWorld) { w.activeErr = errors.New("store down") },
	} {
		t.Run(name, func(t *testing.T) {
			w := newPoolWorld(t, warmSteps())
			fail(w)
			woke, err := w.pool.KeepAwake(context.Background(), testDatabase())
			if err == nil || woke || !w.steps.fenced {
				t.Fatalf("woke %v, err %v, fenced %v", woke, err, w.steps.fenced)
			}
		})
	}
}

// A renewal that failed is tried again at once, not a third of the TTL later.
func TestAFailedRenewalIsRetriedAtOnce(t *testing.T) {
	h := newHoldWorld(t, awakeSteps(), true)
	h.keeper.cfg.TTL, h.keeper.cfg.Poll = 600*time.Millisecond, 5*time.Millisecond
	release, _ := h.hold(t)
	defer release()
	h.holds.setPutErr(errors.New("store down"))
	time.Sleep(250 * time.Millisecond) // the renewal at 200 ms fails
	h.holds.setPutErr(nil)
	before := h.holds.putCount()
	time.Sleep(60 * time.Millisecond) // the next tick would be at 400 ms
	if h.holds.putCount() == before {
		t.Fatal("the hold was not renewed when the store came back")
	}
}

func (m *memHolds) setPutErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.putErr = err
}

// The same wake asked for by a client: cancelled once the fence is lifted, it is
// still finished, or the database would serve with its backups suspended.
func TestAWakeCancelledAfterTheFenceLiftsIsFinished(t *testing.T) {
	steps := warmSteps()
	w := newPoolWorld(t, steps)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.pool.cfg.Steps = &cancelOnUnfence{fakeSteps: steps, notReady: 3, cancel: cancel}
	if err := w.pool.Wake(ctx, testDatabase()); err != nil {
		t.Fatal(err)
	}
	w.pool.WaitWatchers()
	if steps.fenced || steps.suspended {
		t.Fatalf("fenced %v, backups suspended %v", steps.fenced, steps.suspended)
	}
}

type cancelOnUnfence struct {
	*fakeSteps
	// notReady is how many reads after the fence lifted say Postgres is not serving yet.
	notReady int
	cancel   func()
}

func (c *cancelOnUnfence) Pod(ctx context.Context, namespace, pod string) (PodState, error) {
	state, err := c.fakeSteps.Pod(ctx, namespace, pod)
	if !c.fenced && c.notReady > 0 {
		c.notReady--
		state.Ready = false
	}
	return state, err
}

func (c *cancelOnUnfence) SetFence(ctx context.Context, lease Lease, db Database, on bool, at time.Time) error {
	err := c.fakeSteps.SetFence(ctx, lease, db, on, at)
	if !on {
		c.cancel()
	}
	return err
}

// The wait runs out while the pod is still being grown: the wake goes on.
func TestAWakeStillGrowingWhenTheWaitRunsOutIsFinished(t *testing.T) {
	steps := warmSteps()
	h := newHoldWorld(t, steps, true)
	h.keeper.cfg.Wait = 20 * time.Millisecond
	h.pool.cfg.Steps = &slowResize{fakeSteps: steps, until: time.Now().Add(150 * time.Millisecond)}
	release, woke := h.hold(t)
	defer release()
	if !woke || steps.fenced {
		t.Fatalf("woke %v, fenced %v", woke, steps.fenced)
	}
}

// slowResize reports the size applied only after until.
type slowResize struct {
	*fakeSteps
	until time.Time
}

func (s *slowResize) Pod(ctx context.Context, namespace, pod string) (PodState, error) {
	state, err := s.fakeSteps.Pod(ctx, namespace, pod)
	if time.Now().Before(s.until) {
		state.Settled = false
	}
	return state, err
}

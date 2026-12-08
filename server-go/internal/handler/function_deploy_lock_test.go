package handler

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeTurns is the function_turns table with its semantics: one unexpired lease per function, the database's clock
// (here this process's), a take over of an expired one, and a release that only the owner can make.
type fakeTurns struct {
	mu       sync.Mutex
	rows     map[string]fakeTurn
	takes    atomic.Int64
	failWith error
	// writeThenFail: the row is written and the answer is lost
	writeThenFail bool
}

type fakeTurn struct {
	owner   string
	expires time.Time
}

func newFakeTurns() *fakeTurns { return &fakeTurns{rows: map[string]fakeTurn{}} }

func (f *fakeTurns) Take(_ context.Context, projectID, functionID, owner string, ttl time.Duration) (bool, error) {
	f.takes.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	key := projectID + "/" + functionID
	if f.writeThenFail {
		f.rows[key] = fakeTurn{owner: owner, expires: time.Now().Add(ttl)}
		return false, errors.New("answer lost")
	}
	if f.failWith != nil {
		return false, f.failWith
	}
	if row, ok := f.rows[key]; ok && row.expires.After(time.Now()) {
		return false, nil
	}
	f.rows[key] = fakeTurn{owner: owner, expires: time.Now().Add(ttl)}
	return true, nil
}

func (f *fakeTurns) Release(_ context.Context, projectID, functionID, owner string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := projectID + "/" + functionID
	if f.rows[key].owner == owner {
		delete(f.rows, key)
	}
	return nil
}

func (f *fakeTurns) held() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.rows)
}

func twoReplicas() (*deployLocks, *deployLocks, *fakeTurns) {
	turns := newFakeTurns()
	a, b := newTurnLocks(turns), newTurnLocks(turns)
	return a, b, turns
}

func mustAcquire(t *testing.T, d *deployLocks, key string) (context.Context, func()) {
	t.Helper()
	ctx, release, err := d.acquire(t.Context(), key)
	if err != nil {
		t.Fatalf("acquire %s: %v", key, err)
	}
	return ctx, release
}

// Another replica's turn on the same function is waited for, and a different function is not.
func TestDeployLock_AnotherReplicaWaitsForTheTurn(t *testing.T) {
	a, b, _ := twoReplicas()
	_, release := mustAcquire(t, a, "proj_p1/hello")
	got := make(chan struct{})
	go func() {
		if _, unlock, err := b.acquire(t.Context(), "proj_p1/hello"); err == nil {
			unlock()
		}
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("the second replica took the turn while the first held it")
	case <-time.After(250 * time.Millisecond):
	}
	_, other := mustAcquire(t, b, "proj_p1/other")
	other()
	release()
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("the second replica never got the turn after the first gave it up")
	}
}

// Callers of one replica queue in process and only the head polls the lease, so waiting deploys do not each hit the
// database.
func TestDeployLock_OnlyTheHeadOfTheQueuePollsTheLease(t *testing.T) {
	a, b, turns := twoReplicas()
	_, release := mustAcquire(t, a, "proj_p1/hello")
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, unlock, err := b.acquire(t.Context(), "proj_p1/hello"); err == nil {
				unlock()
			}
		}()
	}
	time.Sleep(550 * time.Millisecond)
	if n := turns.takes.Load(); n > 14 {
		t.Errorf("%d takes from 8 waiters on one function: they all poll", n)
	}
	release()
	wg.Wait()
}

// A wait that outlasts the bound says the function is busy and leaves the queue free for the next caller.
func TestDeployLock_ABusyFunctionIsReportedNotWaitedOnForever(t *testing.T) {
	a, b, _ := twoReplicas()
	defer func(old time.Duration) { deployLockWait = old }(deployLockWait)
	deployLockWait = 300 * time.Millisecond
	_, release := mustAcquire(t, a, "proj_p1/hello")
	if _, _, err := b.acquire(t.Context(), "proj_p1/hello"); !errors.Is(err, ErrFunctionBusy) {
		t.Fatalf("waited out the bound with %v, want ErrFunctionBusy", err)
	}
	release()
	_, unlock := mustAcquire(t, b, "proj_p1/hello")
	unlock()
}

// A caller that goes away while waiting does not keep the turn.
func TestDeployLock_ACancelledWaiterLeavesTheQueue(t *testing.T) {
	a, _, _ := twoReplicas()
	_, release := mustAcquire(t, a, "proj_p1/hello")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, _, err := a.acquire(ctx, "proj_p1/hello"); done <- err }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a cancelled waiter got the turn")
	}
	release()
	_, unlock := mustAcquire(t, a, "proj_p1/hello")
	unlock()
}

// Two customers whose modules hang, deployed in a loop, hold no connection and no slot: a third customer's turn
// comes at once, however many of the first two are running.
func TestDeployLock_HungDeploysOfTwoCustomersDoNotDelayAThird(t *testing.T) {
	a, _, turns := twoReplicas()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := []string{"proj_hang1", "proj_hang2"}[i%2] + "/fn" + string(rune('a'+i))
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, release, err := a.acquire(t.Context(), key); err == nil {
					time.Sleep(300 * time.Millisecond)
					release()
				}
			}
		}()
	}
	time.Sleep(150 * time.Millisecond)
	if turns.held() < 12 {
		t.Errorf("only %d of 12 hung deploys hold a turn: they wait on each other", turns.held())
	}
	start := time.Now()
	_, release := mustAcquire(t, a, "proj_third/fn")
	release()
	if took := time.Since(start); took > 200*time.Millisecond {
		t.Errorf("a third customer waited %v behind two customers' hung deploys", took)
	}
	close(stop)
	wg.Wait()
}

// A holder is cut off by its context before its lease can be taken by anyone else: nothing acts after expiry.
func TestDeployLock_AHolderIsStoppedBeforeItsLeaseExpires(t *testing.T) {
	defer func(w, r, m time.Duration) { turnWork, turnRestore, turnMargin = w, r, m }(turnWork, turnRestore, turnMargin)
	turnWork, turnRestore, turnMargin = 150*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond
	a, b, _ := twoReplicas()
	ctx, _ := mustAcquire(t, a, "proj_p1/hello") // the holder hangs and never releases
	stopped := make(chan time.Time, 1)
	go func() { <-ctx.Done(); stopped <- time.Now() }()
	_, unlock, err := b.acquire(t.Context(), "proj_p1/hello")
	if err != nil {
		t.Fatalf("an expired lease was never taken over: %v", err)
	}
	took := time.Now()
	unlock()
	if stoppedAt := <-stopped; !stoppedAt.Before(took) {
		t.Errorf("the holder was still running at %v when the next took the turn at %v", stoppedAt, took)
	}
}

// A turn's context outlives the caller: a request that is closed does not stop work already begun under the turn.
func TestDeployLock_TheTurnContextIsDetachedFromTheRequest(t *testing.T) {
	a, _, _ := twoReplicas()
	request, cancel := context.WithCancel(t.Context())
	ctx, release, err := a.acquire(request, "proj_p1/hello")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	cancel()
	time.Sleep(50 * time.Millisecond)
	if ctx.Err() != nil {
		t.Errorf("the turn's context ended with the request: %v", ctx.Err())
	}
	if _, ok := ctx.Deadline(); !ok {
		t.Error("the turn's context has no deadline")
	}
}

// With the lease table unreachable the turn is refused as unavailable, so a caller can choose what to do.
func TestDeployLock_AnUnreachableLeaseTableIsReportedAsUnavailable(t *testing.T) {
	turns := newFakeTurns()
	turns.failWith = errors.New("connection refused")
	d := newTurnLocks(turns)
	if _, _, err := d.acquire(t.Context(), "proj_p1/hello"); !errors.Is(err, ErrTurnUnavailable) {
		t.Fatalf("got %v, want ErrTurnUnavailable", err)
	}
}

// A take whose answer was lost may have written the row: the owner's row is released at once, so the function is not
// busy for the rest of the lease.
func TestDeployLock_ATakeWhoseAnswerWasLostReleasesItsRow(t *testing.T) {
	turns := newFakeTurns()
	turns.writeThenFail = true
	d := newTurnLocks(turns)
	if _, _, err := d.acquire(t.Context(), "proj_p1/hello"); !errors.Is(err, ErrTurnUnavailable) {
		t.Fatalf("got %v, want ErrTurnUnavailable", err)
	}
	if n := turns.held(); n != 0 {
		t.Errorf("%d lease rows left behind: the function is busy until they expire", n)
	}
}

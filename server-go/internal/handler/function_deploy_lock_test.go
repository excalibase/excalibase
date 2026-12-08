package handler

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// sharedLocks stands in for the platform database's advisory locks: one registry two "replicas" take locks from.
type sharedLocks struct {
	mu       sync.Mutex
	held     map[int64]bool
	attempts atomic.Int64
}

func newSharedLocks() *sharedLocks { return &sharedLocks{held: map[int64]bool{}} }

func (s *sharedLocks) lock(key int64) storage.LeaderLock { return &sharedLock{s: s, key: key} }

type sharedLock struct {
	s   *sharedLocks
	key int64
}

func (l *sharedLock) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	l.s.attempts.Add(1)
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	if l.s.held[l.key] {
		return nil, false, nil
	}
	l.s.held[l.key] = true
	return &sharedLease{l: l}, true, nil
}

type sharedLease struct{ l *sharedLock }

func (s *sharedLease) Release(context.Context) error {
	s.l.s.mu.Lock()
	defer s.l.s.mu.Unlock()
	delete(s.l.s.held, s.l.key)
	return nil
}
func (s *sharedLease) Valid(context.Context) bool { return true }

func twoReplicas() (*deployLocks, *deployLocks, *sharedLocks) {
	shared := newSharedLocks()
	a, b := newDeployLocks(), newDeployLocks()
	a.share(shared.lock, 4)
	b.share(shared.lock, 4)
	return a, b, shared
}

// Another replica's deploy of the same function is waited for, and a different function is not.
func TestDeployLock_AnotherReplicaWaitsForTheTurn(t *testing.T) {
	a, b, _ := twoReplicas()
	release, err := a.acquire(t.Context(), "proj_p1/hello")
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan struct{})
	go func() {
		unlock, err := b.acquire(t.Context(), "proj_p1/hello")
		if err == nil {
			unlock()
		}
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("the second replica took the turn while the first held it")
	case <-time.After(250 * time.Millisecond):
	}
	other, err := b.acquire(t.Context(), "proj_p1/other")
	if err != nil {
		t.Fatalf("a different function had to wait: %v", err)
	}
	other()
	release()
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("the second replica never got the turn after the first gave it up")
	}
}

// Callers of one replica queue in process: only the head of the queue asks the shared lock, so waiting deploys do
// not each poll it (each poll would be a connection of the pool).
func TestDeployLock_OnlyTheHeadOfTheQueueAsksTheSharedLock(t *testing.T) {
	a, b, shared := twoReplicas()
	release, err := a.acquire(t.Context(), "proj_p1/hello")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, err := b.acquire(t.Context(), "proj_p1/hello")
			if err == nil {
				unlock()
			}
		}()
	}
	time.Sleep(550 * time.Millisecond)
	// One poller every deployLockPoll (100 ms) would be about 5 tries; eight would be about 40.
	if n := shared.attempts.Load(); n > 12 {
		t.Errorf("%d tries on the shared lock from 8 waiters: they all poll it", n)
	}
	release()
	wg.Wait()
}

// A wait that outlasts the bound says the function is busy, and leaves the process queue free for the next caller.
func TestDeployLock_ABusyFunctionIsReportedNotWaitedOnForever(t *testing.T) {
	a, b, _ := twoReplicas()
	defer func(old time.Duration) { deployLockWait = old }(deployLockWait)
	deployLockWait = 300 * time.Millisecond
	release, _ := a.acquire(t.Context(), "proj_p1/hello")
	if _, err := b.acquire(t.Context(), "proj_p1/hello"); !errors.Is(err, ErrFunctionBusy) {
		t.Fatalf("waited out the bound with %v, want ErrFunctionBusy", err)
	}
	release()
	unlock, err := b.acquire(t.Context(), "proj_p1/hello")
	if err != nil {
		t.Fatalf("the queue stayed blocked after a caller gave up: %v", err)
	}
	unlock()
}

// A caller that goes away (its request is cancelled) while waiting does not keep the turn.
func TestDeployLock_ACancelledWaiterLeavesTheQueue(t *testing.T) {
	a, _, _ := twoReplicas()
	release, _ := a.acquire(t.Context(), "proj_p1/hello")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := a.acquire(ctx, "proj_p1/hello"); done <- err }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a cancelled waiter got the turn")
	}
	release()
	unlock, err := a.acquire(t.Context(), "proj_p1/hello")
	if err != nil {
		t.Fatalf("the cancelled waiter left the function locked: %v", err)
	}
	unlock()
}

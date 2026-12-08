package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A function's deploy turn (EXC-31): whatever writes the function's record or its copy in the runtime (deploy,
// delete, a secret or egress redeploy, a cold-start redeploy, replay, the runtime's metadata callback) does it
// holding the function's turn. So the deploy that asked later is the one that stays, a slow older check that is
// refused undoes only its own write, and a delete cannot be undone by a deploy that was already running.
//
// The turn is held in two steps. Callers on one replica queue in process, in the order they asked, so only the
// head of the queue goes to the shared step; that one polls a Postgres advisory lock, which is one the other
// replicas see, is freed by the database when its holder's connection dies (a crashed replica cannot keep it), and
// holds no connection while it waits. Without a platform database (a single host's file store) the process step
// is the whole lock.
type deployLocks struct {
	mu     sync.Mutex
	locks  map[string]*deployLock
	shared func(key int64) storage.LeaderLock
}

type deployLock struct {
	slot    chan struct{}
	waiting int
}

const (
	deployLockPrefix = "function-deploy:"
	deployLockPoll   = 100 * time.Millisecond
)

// deployLockWait bounds how long a caller waits for another replica's deploy of the same function.
var deployLockWait = 2 * time.Minute

// ErrFunctionBusy is a function whose deploy turn stayed with someone else for the whole wait.
var ErrFunctionBusy = errors.New("another change to this function is still running")

func newDeployLocks() *deployLocks { return &deployLocks{locks: map[string]*deployLock{}} }

// ShareDeployLock makes the turn hold across every replica sharing lock's database (a pool of its own, never the
// lifecycle one). Call it before serving.
func (h *FunctionHandler) ShareDeployLock(lock func(key int64) storage.LeaderLock) {
	h.deploys.shared = lock
}

// turn waits for the function's turn, or for ctx. The returned func gives it up.
func (h *FunctionHandler) turn(ctx context.Context, projectID, fnID string) (func(), error) {
	return h.deploys.acquire(ctx, projectID+"/"+fnID)
}

func (d *deployLocks) acquire(ctx context.Context, key string) (func(), error) {
	if d == nil {
		return func() {
			// no lock was configured: nothing to give up
		}, nil
	}
	leave, err := d.queue(ctx, key)
	if err != nil {
		return nil, err
	}
	if d.shared == nil {
		return leave, nil
	}
	unlock, err := storage.HoldWait(ctx, d.shared(storage.LockKey(deployLockPrefix, key)), deployLockWait, deployLockPoll)
	if err != nil {
		leave()
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return nil, ErrFunctionBusy
		}
		return nil, fmt.Errorf("function deploy lock: %w", err)
	}
	return func() {
		unlock()
		leave()
	}, nil
}

// queue is the in-process step: one holder at a time per key, waiters in the order they came.
func (d *deployLocks) queue(ctx context.Context, key string) (func(), error) {
	d.mu.Lock()
	lock, ok := d.locks[key]
	if !ok {
		lock = &deployLock{slot: make(chan struct{}, 1)}
		d.locks[key] = lock
	}
	lock.waiting++
	d.mu.Unlock()

	select {
	case lock.slot <- struct{}{}:
		return func() { <-lock.slot; d.forget(key, lock) }, nil
	case <-ctx.Done():
		d.forget(key, lock)
		return nil, ctx.Err()
	}
}

func (d *deployLocks) forget(key string, lock *deployLock) {
	d.mu.Lock()
	defer d.mu.Unlock()
	lock.waiting--
	if lock.waiting == 0 {
		delete(d.locks, key)
	}
}

// writeTurnError answers a caller that could not get the function's turn.
func writeTurnError(w http.ResponseWriter, err error) {
	w.Header().Set(headerRetryAfter, "5")
	if errors.Is(err, ErrFunctionBusy) {
		httpError(w, ErrFunctionBusy.Error()+"; try again in a moment", http.StatusServiceUnavailable)
		return
	}
	httpError(w, "the function could not be changed right now; try again", http.StatusServiceUnavailable)
}

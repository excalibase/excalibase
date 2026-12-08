package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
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
	mu       sync.Mutex
	locks    map[string]*deployLock
	projects map[string]*projectHolders
	shared   func(key int64) storage.LeaderLock
	holders  chan struct{} // one slot per connection the shared step may hold at once
}

type deployLock struct {
	slot    chan struct{}
	waiting int
}

// projectHolders bounds how many of one project's turns hold a connection at once.
type projectHolders struct {
	slots   chan struct{}
	waiting int
}

const (
	deployLockPrefix  = "function-deploy:"
	deployLockPoll    = 100 * time.Millisecond
	deployLockRelease = 10 * time.Second
	// perProjectHolders is how many connections one project's deploys may hold at once on one replica. The rest of
	// its deploys wait without one, so one project can never hold more than one slot and the other projects keep
	// the rest.
	perProjectHolders = 1
)

// deployLockWait bounds how long a caller waits for a slot or for another replica's deploy of the same function.
var deployLockWait = 2 * time.Minute

// ErrFunctionBusy is a function whose deploy turn stayed with someone else for the whole wait.
var ErrFunctionBusy = errors.New("another change to this function is still running")

func newDeployLocks() *deployLocks {
	return &deployLocks{locks: map[string]*deployLock{}, projects: map[string]*projectHolders{}}
}

// ShareDeployLock makes the turn hold across every replica sharing lock's database. lock is the inner lock pool, which
// the function secrets, backup names, the storage budget and MySQL runs share. A check runs the customer's code for
// seconds with the connection held, so the number of turns holding one is bounded to holders, a small share of that
// pool (see postgres.DeployLockHolders), and the rest wait without one. Call it before serving.
func (h *FunctionHandler) ShareDeployLock(lock func(key int64) storage.LeaderLock, holders int) {
	h.deploys.share(lock, holders)
}

func (d *deployLocks) share(lock func(key int64) storage.LeaderLock, holders int) {
	d.shared = lock
	d.holders = make(chan struct{}, max(1, holders))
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
	release, err := d.holdShared(ctx, key)
	if err != nil {
		leave()
		return nil, err
	}
	return func() {
		release()
		leave()
	}, nil
}

// holdShared takes the advisory lock by trying it, and a try holds a slot of the project and a slot of the replica
// (a try takes a connection). Waiting between tries holds neither, so a deploy waiting for another replica's deploy
// of the same function takes no slot and no connection, and one project cannot keep another's tries out.
func (d *deployLocks) holdShared(ctx context.Context, key string) (func(), error) {
	waitCtx, cancel := context.WithTimeout(ctx, deployLockWait)
	defer cancel()
	project, _, _ := strings.Cut(key, "/")
	lock := d.shared(storage.LockKey(deployLockPrefix, key))
	for {
		lease, leave, err := d.tryShared(waitCtx, project, lock)
		if err != nil {
			return nil, busyOrErr(ctx, err)
		}
		if lease != nil {
			return func() {
				releaseCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), deployLockRelease)
				defer stop()
				if err := lease.Release(releaseCtx); err != nil {
					log.Printf("ERROR: release function deploy lock: %v", err)
				}
				leave()
			}, nil
		}
		timer := time.NewTimer(deployLockPoll)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			return nil, busyOrErr(ctx, waitCtx.Err())
		case <-timer.C:
		}
	}
}

// tryShared makes one try at the lock with the slots held. It returns the lease and the func that gives the slots
// back when it got it; when it did not, the slots are already back and the lease is nil.
func (d *deployLocks) tryShared(ctx context.Context, project string, lock storage.LeaderLock) (storage.LeaderLease, func(), error) {
	leaveProject, err := d.projectSlot(ctx, project)
	if err != nil {
		return nil, nil, err
	}
	select {
	case d.holders <- struct{}{}:
	case <-ctx.Done():
		leaveProject()
		return nil, nil, ctx.Err()
	}
	leave := func() {
		<-d.holders
		leaveProject()
	}
	lease, got, err := lock.Acquire(ctx)
	if err != nil && !errors.Is(err, storage.ErrPoolBusy) {
		leave()
		return nil, nil, err
	}
	if !got {
		leave()
		return nil, nil, nil
	}
	return lease, leave, nil
}

func busyOrErr(ctx context.Context, err error) error {
	if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return ErrFunctionBusy
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("function deploy lock: %w", err)
}

func (d *deployLocks) projectSlot(ctx context.Context, project string) (func(), error) {
	d.mu.Lock()
	holders, ok := d.projects[project]
	if !ok {
		holders = &projectHolders{slots: make(chan struct{}, perProjectHolders)}
		d.projects[project] = holders
	}
	holders.waiting++
	d.mu.Unlock()
	leave := func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		holders.waiting--
		if holders.waiting == 0 {
			delete(d.projects, project)
		}
	}
	select {
	case holders.slots <- struct{}{}:
		return func() {
			<-holders.slots
			leave()
		}, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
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

package handler

import (
	"context"
	"sync"
)

// deployLocks serializes the deploys of one function (EXC-31): a deploy runs its whole check, store write,
// runtime load and commit or undo, before the next one for the same function starts. So the deploy that asked later
// is the one that stays, and a slow older check that is refused undoes only its own write, never a newer
// accepted one. Different functions do not wait for each other. The lock is in this process: provisioning is the
// only writer of a function's record and runs one instance per platform.
type deployLocks struct {
	mu    sync.Mutex
	locks map[string]*deployLock
}

type deployLock struct {
	slot    chan struct{}
	waiting int
}

func newDeployLocks() *deployLocks { return &deployLocks{locks: map[string]*deployLock{}} }

// acquire waits for the function's turn, or for ctx. The returned func gives the turn up.
func (d *deployLocks) acquire(ctx context.Context, key string) (func(), error) {
	if d == nil {
		return func() {}, nil
	}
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

package handler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
)

// A function's turn (EXC-31): whatever writes the function's record or its copy in the runtime (deploy, delete, a secret
// or egress redeploy, a cold-start redeploy, the platform's replay, the runtime's metadata callback) does it holding the
// function's turn. So the deploy that asked later is the one that stays, a slow older check that is refused undoes only
// its own write, and a delete cannot be undone by a deploy that was already running.
//
// The turn has two steps. Callers on one replica queue in process in the order they asked, and only the head of the queue
// goes on to the shared step: a lease row in function_turns, which the other replicas see. The row holds no connection
// and no slot of any pool, so one customer's hung module delays only that customer's own function; it names an owner
// and an expiry on the database's clock, and is deleted when the turn ends. A holder whose replica crashed is not waited
// for past the expiry.
//
// Everything inside a turn runs under a context that is detached from the request (a caller who closes the tab does not
// stop a deploy half done) and ends turnWork after the turn began. The lease lasts turnWork + turnRestore + turnMargin,
// so the work, the 30 s it may need to put the runtime back, and a margin are over before another replica can take the
// turn over. Nothing renews a lease: a holder that is cut off at its deadline is simply over.
//
// While the previous release is still running beside this one during an upgrade, nothing orders the two; that is no
// different from before the turn existed.
var (
	turnWork        = 90 * time.Second
	turnRestore     = 30 * time.Second
	turnMargin      = 30 * time.Second
	deployLockWait  = 2 * time.Minute
	deployLockPoll  = 200 * time.Millisecond
	turnReleaseWait = 10 * time.Second
)

// ErrFunctionBusy is a function whose turn stayed with someone else for the whole wait.
var ErrFunctionBusy = errors.New("another change to this function is still running")

// ErrTurnUnavailable is a turn that could not be asked for: the lease table did not answer.
var ErrTurnUnavailable = errors.New("the function turn could not be taken")

type deployLocks struct {
	mu    sync.Mutex
	locks map[string]*deployLock
	turns edgefn.TurnStore // nil: the turn is this process's queue alone
}

type deployLock struct {
	slot    chan struct{}
	waiting int
}

func newDeployLocks() *deployLocks { return &deployLocks{locks: map[string]*deployLock{}} }

func newTurnLocks(turns edgefn.TurnStore) *deployLocks {
	d := newDeployLocks()
	d.turns = turns
	return d
}

// UseTurnStore makes the turn hold across every replica sharing the store. Call it before serving.
func (h *FunctionHandler) UseTurnStore(turns edgefn.TurnStore) { h.deploys.turns = turns }

// turn waits for the function's turn, or for ctx, and returns the context the work runs under and what gives the turn up.
func (h *FunctionHandler) turn(ctx context.Context, projectID, fnID string) (context.Context, func(), error) {
	return h.deploys.acquire(ctx, projectID+"/"+fnID)
}

// turnOnThisReplica is the turn without the lease: this process's queue alone. A cold-start invoke falls back to it
// when the lease table cannot be reached, which is what it did before the turn existed.
func (h *FunctionHandler) turnOnThisReplica(ctx context.Context, projectID, fnID string) (context.Context, func(), error) {
	return h.deploys.acquireWith(ctx, projectID+"/"+fnID, false)
}

func (d *deployLocks) acquire(ctx context.Context, key string) (context.Context, func(), error) {
	return d.acquireWith(ctx, key, true)
}

func (d *deployLocks) acquireWith(ctx context.Context, key string, shared bool) (context.Context, func(), error) {
	if d == nil {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), turnWork)
		return work, cancel, nil
	}
	leave, err := d.queue(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	var owner, projectID, fnID string
	if shared && d.turns != nil {
		projectID, fnID, _ = strings.Cut(key, "/")
		if owner, err = newOwner(); err == nil {
			err = d.takeLease(ctx, projectID, fnID, owner)
		}
		if err != nil {
			d.releaseQuietly(ctx, projectID, fnID, owner)
			leave()
			return nil, nil, err
		}
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), turnWork)
	return work, func() {
		cancel()
		if owner != "" {
			releaseCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), turnReleaseWait)
			defer stop()
			if err := d.turns.Release(releaseCtx, projectID, fnID, owner); err != nil {
				log.Printf("WARN: release the turn of %s: %v (it ends by itself)", key, err)
			}
		}
		leave()
	}, nil
}

// releaseQuietly deletes the owner's row after a take that failed: its answer may have been lost after the write, and
// the function would be busy until the lease expires. Nothing is logged when there was no row to delete.
func (d *deployLocks) releaseQuietly(ctx context.Context, projectID, fnID, owner string) {
	if owner == "" {
		return
	}
	releaseCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), turnReleaseWait)
	defer stop()
	_ = d.turns.Release(releaseCtx, projectID, fnID, owner)
}

// takeLease polls the lease row until it is taken, ctx ends, or deployLockWait passes (ErrFunctionBusy). Only the head
// of this replica's queue gets here, and each try is one short statement, so a waiting deploy holds nothing.
func (d *deployLocks) takeLease(ctx context.Context, projectID, fnID, owner string) error {
	waitCtx, cancel := context.WithTimeout(ctx, deployLockWait)
	defer cancel()
	ttl := turnWork + turnRestore + turnMargin
	for {
		got, err := d.turns.Take(waitCtx, projectID, fnID, owner, ttl)
		if err != nil {
			return leaseError(ctx, waitCtx, err)
		}
		if got {
			return nil
		}
		timer := time.NewTimer(jittered(deployLockPoll))
		select {
		case <-waitCtx.Done():
			timer.Stop()
			return leaseError(ctx, waitCtx, nil)
		case <-timer.C:
		}
	}
}

// leaseError says why a take stopped: the caller left, the wait ran out (busy), or the lease table failed.
func leaseError(ctx, waitCtx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case waitCtx.Err() != nil:
		return ErrFunctionBusy
	default:
		return fmt.Errorf("%w: %w", ErrTurnUnavailable, err)
	}
}

// jittered spreads polls of replicas that started waiting together: between half and one and a half of every.
func jittered(every time.Duration) time.Duration {
	spread, err := rand.Int(rand.Reader, big.NewInt(int64(every)))
	if err != nil {
		return every
	}
	return every/2 + time.Duration(spread.Int64())
}

func newOwner() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("%w: %w", ErrTurnUnavailable, err)
	}
	return hex.EncodeToString(raw), nil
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
	overbreak.NothingRan(w)
	w.Header().Set(headerRetryAfter, "5")
	if errors.Is(err, ErrFunctionBusy) {
		httpError(w, ErrFunctionBusy.Error()+"; try again in a moment", http.StatusServiceUnavailable)
		return
	}
	httpError(w, "the function could not be changed right now; try again", http.StatusServiceUnavailable)
}

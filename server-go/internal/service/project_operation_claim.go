package service

import (
	"context"
	"fmt"
	"hash/fnv"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ProjectOperation names the lifecycle operation holding a project's lease.
// It appears in the log and in what a refused caller is told; it is NOT part
// of the lease key, because the whole point is that these operations exclude
// one another.
type ProjectOperation string

const (
	OperationDeletion    ProjectOperation = "deletion"
	OperationPause       ProjectOperation = "pause"
	OperationResume      ProjectOperation = "resume"
	OperationRotation    ProjectOperation = "rotation"
	OperationUpgrade     ProjectOperation = "version upgrade"
	OperationMaintenance ProjectOperation = "maintenance window change"
	OperationDeploy      ProjectOperation = "deploy"
	OperationTLSChange   ProjectOperation = "TLS setting change"
	OperationAllowList   ProjectOperation = "allow-list change"
	// OperationPublicPort is a customer opening or closing the public database port.
	OperationPublicPort ProjectOperation = "public port change"
	OperationIsolation  ProjectOperation = "address isolation"
	OperationBanChange  ProjectOperation = "blocked address change"
	// OperationSuspensionRestore publishes a project's public port again after an unsuspend.
	OperationSuspensionRestore ProjectOperation = "suspension restore"
	OperationRollbackRetry     ProjectOperation = "rollback retry"
	// OperationWatcherRestart redeploys a running project's CDC watcher onto a renewed certificate.
	OperationWatcherRestart ProjectOperation = "watcher restart"
	// OperationEventsToCheck stores the scheduled events a restore left off (EXC-1378).
	OperationEventsToCheck ProjectOperation = "scheduled events after a restore"
	// OperationPromote turns a read replica into a standalone primary (EXC-956).
	OperationPromote ProjectOperation = "replica promotion"
)

// ErrProjectOperationRunning is what every caller refused the project's
// lifecycle lease is told. It names no operation on purpose: for an advisory
// lease the holder's identity is not knowable, and guessing produced the
// worst kind of message — a DELETE blocked by a pause was told to wait for a
// deletion that did not exist. It wraps storage.ErrProjectBusy so the gate
// and the handlers keep answering 409 for it.
var ErrProjectOperationRunning = fmt.Errorf(
	"%w: another operation on this project is running; retry when it finishes", storage.ErrProjectBusy)

// ProjectOperationClaimer grants one mutating lifecycle operation at a time
// per project, across every control-plane replica.
//
// Without it these operations interleave on a last-writer-wins row: replica A
// stops a project's pods, and before it can record PAUSED replica B is asked
// to resume, sees PAUSING over a stopped workload, starts the database, and
// A then writes PAUSED over something that is running. The lease is what
// makes "one operation at a time" true rather than hoped for.
//
// Claim reports whether this caller now holds the project. The returned
// release must be called when the run ends, on every path.
type ProjectOperationClaimer interface {
	Claim(ctx context.Context, projectID string, op ProjectOperation) (release func(), claimed bool, err error)
}

// inProcessOperationClaimer serialises lifecycle operations inside one
// control-plane process. It is the default; deployments running several
// replicas against one platform database wire the advisory-lock claimer so
// the lease holds across them.
type inProcessOperationClaimer struct {
	mu      sync.Mutex
	running map[string]*ProjectOperation
	runners map[string]bool
}

// NewInProcessOperationClaimer serialises lifecycle operations inside one
// process. Correct for a single replica and for stores with no advisory
// locks; a multi-replica control plane wires the advisory-lock claimer.
func NewInProcessOperationClaimer() ProjectOperationClaimer {
	return newInProcessOperationClaimer()
}

func newInProcessOperationClaimer() *inProcessOperationClaimer {
	return &inProcessOperationClaimer{running: map[string]*ProjectOperation{}, runners: map[string]bool{}}
}

func (c *inProcessOperationClaimer) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, busy := c.running[projectID]; busy {
		return nil, false, nil
	}
	// Its own for each claim, so that a later one of the same project is not taken for it.
	mine := &op
	c.running[projectID] = mine
	noteLease(ctx, func(context.Context) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.running[projectID] == mine
	})
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.running, projectID)
	}, true, nil
}

// advisoryOperationClaimer holds the lease as a Postgres advisory lock, so it
// is visible to every replica sharing the platform database and is released
// automatically if the holder's connection dies. Unlike the schedulers'
// standing leadership, this lease is per call: it covers exactly one run.
type advisoryOperationClaimer struct {
	newLock func(key int64) storage.LeaderLock
	inner   func(key int64) storage.LeaderLock
	// nested bounds the inner pool's connections that second leases hold: the rest is for the short locks of the
	// other customers (function secrets, disk room, a backup's name). nil bounds nothing.
	nested chan struct{}
}

// NewAdvisoryOperationClaimer builds a claimer over per-project advisory
// locks. newLock returns a lock for one int64 key, derived from the project.
func NewAdvisoryOperationClaimer(newLock func(key int64) storage.LeaderLock) ProjectOperationClaimer {
	return &advisoryOperationClaimer{newLock: newLock, inner: newLock}
}

// NewNestingOperationClaimer is NewAdvisoryOperationClaimer with a second pool for the lease a run takes while it
// holds one (the apps a deletion stops). From one pool, runs that each hold a lease and wait for another could wait
// for each other. The keys are the database's, so a lease of either pool keeps everybody out.
func NewNestingOperationClaimer(newLock, inner func(key int64) storage.LeaderLock, innerConns int) ProjectOperationClaimer {
	return &advisoryOperationClaimer{newLock: newLock, inner: inner, nested: make(chan struct{}, max(1, innerConns-2))}
}

// enterNested waits for one of the places second leases have, as AcquireQueued waits for a connection.
func (c *advisoryOperationClaimer) enterNested(ctx context.Context) (func(), error) {
	if c.nested == nil || !holdsLease(ctx) {
		return func() {}, nil
	}
	if ctx.Done() == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, storage.PoolWait)
		defer cancel()
	}
	if err := enter(ctx, c.nested); err != nil {
		return nil, err
	}
	return func() { <-c.nested }, nil
}

func (c *advisoryOperationClaimer) lock(ctx context.Context, key int64) storage.LeaderLock {
	if holdsLease(ctx) {
		return c.inner(key)
	}
	return c.newLock(key)
}

func (c *advisoryOperationClaimer) Claim(ctx context.Context, projectID string, _ ProjectOperation) (func(), bool, error) {
	// One lease per claim: the run that took it is the only thing that can
	// give it back, and a run that lost holds nothing to give back.
	// A full pool is waited for here, for every caller; a project in use is not.
	ctx, cancel := waitingUntil(ctx)
	defer cancel()
	leave, err := c.enterNested(ctx)
	if err != nil {
		return nil, false, err
	}
	lease, got, err := storage.AcquireQueued(ctx, c.lock(ctx, projectLifecycleLockKey(projectID)))
	if err != nil || !got {
		leave()
		return nil, false, err
	}
	// Asked on the session that holds the key, so another holder does not count.
	noteLease(ctx, lease.Valid)
	return sync.OnceFunc(func() {
		_ = lease.Release(context.WithoutCancel(ctx))
		leave()
	}), true, nil
}

// lifecycleLockPrefix is effectively a wire format: replicas only exclude one
// another while they agree on it, so changing it would leave a rolling deploy
// with two populations taking different keys for the same project. It keeps
// the name deletion first used for that reason.
const lifecycleLockPrefix = "project-deletion:"

// projectLifecycleLockKey maps a project id onto the advisory-lock key space.
// One key per PROJECT, not per operation — pause, resume and deletion must
// exclude each other, which they cannot do from separate keys. The high bit
// is cleared so the key is always a positive int64.
func projectLifecycleLockKey(projectID string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(lifecycleLockPrefix + projectID))
	return int64(h.Sum64() &^ (1 << 63))
}

// ClaimPromotionRunner is the claim of the process that runs a replica's promotion (EXC-956). It is a key of its
// own, taken for the whole run and by nothing else, so reading whether a run is alive never takes the lifecycle
// lease and never makes another operation busy.
func (c *inProcessOperationClaimer) ClaimPromotionRunner(_ context.Context, projectID string) (func(), bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runners[projectID] {
		return nil, false, nil
	}
	c.runners[projectID] = true
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.runners, projectID)
	}, true, nil
}

func (c *advisoryOperationClaimer) ClaimPromotionRunner(ctx context.Context, projectID string) (func(), bool, error) {
	lease, got, err := storage.AcquireQueued(ctx, c.lock(ctx, promotionRunnerLockKey(projectID)))
	if err != nil || !got {
		return nil, false, err
	}
	return func() { _ = lease.Release(context.WithoutCancel(ctx)) }, true, nil
}

// promotionRunnerLockKey is the advisory key of a replica's promotion run, apart from its lifecycle key.
func promotionRunnerLockKey(projectID string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("replica-promotion-runner:" + projectID))
	return int64(h.Sum64() &^ (1 << 63))
}

// promotionRunnerClaimer is what a claimer offers to hold a promotion run.
type promotionRunnerClaimer interface {
	ClaimPromotionRunner(ctx context.Context, projectID string) (release func(), claimed bool, err error)
}

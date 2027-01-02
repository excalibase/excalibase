package warmpool

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/logsafe"
)

// The pool's actions, as audit and metrics name them.
const (
	ActionSleepWarm = "sleep-warm"
	ActionSleepCold = "sleep-cold"
	ActionWarm      = "warm"
	ActionCool      = "cool"
	ActionWake      = "wake"
)

var (
	// ErrStepTimeout is a wait that ran out: Postgres did not stop, the pod did
	// not appear, the kubelet did not apply a size, or Postgres did not serve.
	ErrStepTimeout = errors.New("warmpool: timed out")
	// ErrResizeInfeasible is a size the node cannot give the pod. A wake stops
	// there, fenced: serving at the warm size would oversell.
	ErrResizeInfeasible = errors.New("warmpool: the node cannot give the pod its size")
	// ErrNotPoolDatabase refuses a database in a state the step does not start from.
	ErrNotPoolDatabase = errors.New("warmpool: the database is not in the state this step starts from")
	// ErrWatchersStopped is a sleep that stopped a database's watchers, failed,
	// and had nothing to start them again: the database serves without them.
	ErrWatchersStopped = errors.New("warmpool: the watchers were stopped and nothing restarted them")
)

// Database is a serverless database as the pool acts on it: its CNPG Cluster,
// its single instance pod (whose claim has the pod's name) and its sold size.
type Database struct {
	ProjectID string
	Namespace string
	Cluster   string
	Pod       string
	Sold      Size
}

// Disk is the database's data disk.
func (d Database) Disk() DiskID { return DiskID{Namespace: d.Namespace, PVC: d.Pod} }

func (d Database) validate() error {
	if d.ProjectID == "" || d.Cluster == "" || d.Pod == "" {
		return fmt.Errorf("%w: a database needs a project, a cluster and a pod", ErrInvalidDisk)
	}
	if d.Sold.CPUMilli <= 0 || d.Sold.MemBytes <= 0 {
		return fmt.Errorf("%w: %s has no sold size", ErrInvalidDisk, d.Cluster)
	}
	return d.Disk().Validate()
}

// Leases takes, renews and releases disk leases (Fence).
type Leases interface {
	Take(ctx context.Context, disk DiskID, holder string) (Lease, error)
	Renew(ctx context.Context, lease Lease) error
	Release(ctx context.Context, lease Lease) error
}

// Timeouts bound each wait of a sequence.
type Timeouts struct {
	Poll   time.Duration
	Stop   time.Duration
	Start  time.Duration
	Resize time.Duration
	Ready  time.Duration
}

// PoolConfig is what a Pool acts through.
type PoolConfig struct {
	Leases   Leases
	Attacher Attacher
	Steps    Steps
	Record   Recorder
	// Holder names this replica in the lease table.
	Holder string
	// Warm is the size a warm pod shrinks to.
	Warm     Size
	Timeouts Timeouts
	Now      func() time.Time
	// Active reports whether the project's stored status is still ACTIVE. A warm
	// asks it under the disk's lease: a pause records PAUSING before it takes
	// that lease, so a database its owner paused is never warmed.
	Active func(ctx context.Context, projectID string) (bool, error)
	// AfterWake runs whenever a database serves again after its watchers were
	// stopped: once a wake is done, and when a sleep fails after stopping them.
	// The control plane restarts the watchers there (part C). Optional: without
	// it, a sleep that fails after stopping the watchers returns ErrWatchersStopped.
	AfterWake func(ctx context.Context, db Database) error
	// WatchersStopped hears a restart that failed after Wake had answered: the
	// database serves without its watchers (ErrWatchersStopped). Optional: it is logged.
	WatchersStopped func(db Database, err error)
	// Room checks the server has room for a wake before it grows anything
	// (EXC-995). Optional: without it a wake grows unchecked, as before.
	Room RoomReserver
}

// RoomReserver takes the server's turn for a wake and checks its room; the
// returned release gives the turn back.
type RoomReserver interface {
	Reserve(ctx context.Context, db Database, pod PodState) (func(), error)
}

// Pool puts serverless databases to sleep and wakes them (EXC-994). Each action
// holds the database's disk lease from start to end and renews it while it waits.
type Pool struct {
	cfg PoolConfig
	// restarts counts the watcher restarts still running after a wake answered.
	restarts sync.WaitGroup
}

// NewPool returns a Pool.
func NewPool(cfg PoolConfig) (*Pool, error) {
	switch {
	case cfg.Leases == nil || cfg.Attacher == nil || cfg.Steps == nil || cfg.Record == nil:
		return nil, errors.New("warmpool: a pool needs leases, an attacher, steps and a recorder")
	case cfg.Holder == "":
		return nil, errors.New("warmpool: a pool needs a lease holder name")
	case cfg.Active == nil:
		return nil, errors.New("warmpool: a pool needs the projects' status")
	case cfg.Warm.CPUMilli <= 0 || cfg.Warm.MemBytes <= 0:
		return nil, errors.New("warmpool: a pool needs a warm size")
	case cfg.Timeouts.Poll <= 0 || cfg.Timeouts.Stop <= 0 || cfg.Timeouts.Start <= 0 || cfg.Timeouts.Resize <= 0 || cfg.Timeouts.Ready <= 0:
		return nil, errors.New("warmpool: every wait needs a poll interval and a timeout")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Pool{cfg: cfg}, nil
}

// SleepWarm puts an awake database to sleep and keeps its pod, fenced and shrunk.
func (p *Pool) SleepWarm(ctx context.Context, db Database) error {
	return p.run(ctx, ActionSleepWarm, db, p.sleepWarm)
}

// SleepCold puts an awake database to sleep without a pod (hibernated, fenced).
func (p *Pool) SleepCold(ctx context.Context, db Database) error {
	return p.run(ctx, ActionSleepCold, db, p.sleepCold)
}

// Warm gives a cold sleeping database its pod back, fenced and shrunk.
func (p *Pool) Warm(ctx context.Context, db Database) error {
	return p.run(ctx, ActionWarm, db, p.warm)
}

// Cool takes a warm sleeping database's pod away; its disk stays.
func (p *Pool) Cool(ctx context.Context, db Database) error {
	return p.run(ctx, ActionCool, db, p.cool)
}

// Wake brings a sleeping database back at its full sold size and returns once
// it serves. Its nightly backup resumes and its watchers restart through
// AfterWake afterwards, in the background and under the same disk lease: the restart is a Helm install that
// waits for the watcher pod, 14 of the 21 s of a wake on staging, and no client
// needs it to run a query. A restart that fails goes to WatchersStopped.
func (p *Pool) Wake(ctx context.Context, db Database) error {
	if err := db.validate(); err != nil {
		return err
	}
	started := p.cfg.Now()
	lease, err := p.cfg.Leases.Take(ctx, db.Disk(), p.cfg.Holder)
	if err == nil {
		err = p.wake(ctx, db, lease)
	}
	handOver := err == nil && p.cfg.AfterWake != nil
	if err == nil && !handOver {
		err = p.resumeBackups(ctx, db)
	}
	if !handOver && lease.Token != 0 {
		err = p.release(ctx, ActionWake, lease, err)
	}
	p.cfg.Record.Step(ctx, StepRecord{Action: ActionWake, DB: db, Token: lease.Token, Took: p.cfg.Now().Sub(started), Err: err})
	if handOver {
		p.restarts.Add(1)
		go p.restartAfterWake(context.WithoutCancel(ctx), db, lease)
	}
	return err
}

// WaitWatchers returns once every watcher restart a wake left running is done.
func (p *Pool) WaitWatchers() { p.restarts.Wait() }

// watchersStopped wraps why a database's watchers did not restart.
func watchersStopped(db Database, cause error) error {
	return fmt.Errorf("%w: %s: %w", ErrWatchersStopped, db.ProjectID, cause)
}

// restartAfterWake restarts the watchers under the wake's lease, then gives it back.
func (p *Pool) restartAfterWake(ctx context.Context, db Database, lease Lease) {
	defer p.restarts.Done()
	if err := p.resumeBackups(ctx, db); err != nil {
		log.Printf("ERROR: serverless warm pool: %s serves with its nightly backup suspended until its next wake: %v", logsafe.Value(db.ProjectID), err)
	}
	err := p.afterWake(ctx, db, lease)
	if err != nil {
		err = watchersStopped(db, err)
	}
	err = p.release(ctx, ActionWake, lease, err)
	if err == nil {
		return
	}
	if p.cfg.WatchersStopped != nil {
		p.cfg.WatchersStopped(db, err)
		return
	}
	log.Printf("ERROR: serverless warm pool: %v", err)
}

// WakeOnResume is Wake for a user's resume, which restarts the watchers itself
// once the database serves: it holds the project, so AfterWake is not run.
func (p *Pool) WakeOnResume(ctx context.Context, db Database) error {
	return p.run(ctx, ActionWake, db, func(ctx context.Context, db Database, lease Lease) error {
		if err := p.wake(ctx, db, lease); err != nil {
			return err
		}
		return p.resumeBackups(ctx, db)
	})
}

// backupResumeTries bounds the tries to hand a woken database its nightly backup back.
const backupResumeTries = 3

func (p *Pool) resumeBackups(ctx context.Context, db Database) error {
	var err error
	for try := 1; try <= backupResumeTries; try++ {
		if err = p.cfg.Steps.SetBackupsSuspended(ctx, db.Namespace, db.ProjectID, false); err == nil {
			return nil
		}
		if try == backupResumeTries {
			break
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(p.cfg.Timeouts.Poll):
		}
	}
	return err
}

func (p *Pool) run(ctx context.Context, action string, db Database, step func(context.Context, Database, Lease) error) error {
	if err := db.validate(); err != nil {
		return err
	}
	started := p.cfg.Now()
	lease, err := p.cfg.Leases.Take(ctx, db.Disk(), p.cfg.Holder)
	if err == nil {
		err = p.release(ctx, action, lease, step(ctx, db, lease))
	}
	p.cfg.Record.Step(ctx, StepRecord{Action: action, DB: db, Token: lease.Token, Took: p.cfg.Now().Sub(started), Err: err})
	return err
}

// release gives the lease back after a step. A step that landed stays reported
// as landed when only the release fails: the lease lapses on its own, and a
// reported failure would stop Resume before it publishes the woken database
// (review of PR 1004, as Hibernation.release for PR 1001).
func (p *Pool) release(ctx context.Context, action string, lease Lease, stepErr error) error {
	releaseErr := p.cfg.Leases.Release(context.WithoutCancel(ctx), lease)
	if releaseErr == nil {
		return stepErr
	}
	releaseErr = fmt.Errorf("release the lease after %s on %s: %w", action, lease.Disk.Key(), releaseErr)
	if stepErr != nil {
		return errors.Join(stepErr, releaseErr)
	}
	log.Printf("WARN: serverless warm pool: %s landed, the lease lapses on its own: %v", action, releaseErr)
	return nil
}

func (p *Pool) sleepWarm(ctx context.Context, db Database, lease Lease) error {
	if err := p.stopServing(ctx, db, lease); err != nil {
		return err
	}
	if err := p.wait(ctx, lease, "postgres to stop", p.cfg.Timeouts.Stop, p.stopped(db)); err != nil {
		return err
	}
	return p.shrink(ctx, db, lease)
}

func (p *Pool) sleepCold(ctx context.Context, db Database, lease Lease) error {
	if err := p.stopServing(ctx, db, lease); err != nil {
		return err
	}
	return p.removePod(ctx, db, lease)
}

// stopServing suspends the backup, stops the watchers and fences the database.
// A fence that was not set hands the backup and the watchers back: the database
// still serves (review of PR 1004).
func (p *Pool) stopServing(ctx context.Context, db Database, lease Lease) error {
	if err := p.cfg.Steps.SetBackupsSuspended(ctx, db.Namespace, db.ProjectID, true); err != nil {
		return err
	}
	if err := p.cfg.Steps.StopReplication(ctx, db.Namespace, db.ProjectID); err != nil {
		return p.undoBackupSuspend(ctx, db, p.restartWatchers(ctx, db, lease, err))
	}
	if err := p.cfg.Steps.SetFence(ctx, lease, db, true, p.cfg.Now()); err != nil {
		return p.undoBackupSuspend(ctx, db, p.restartWatchers(ctx, db, lease, err))
	}
	return nil
}

// restartWatchers starts the watchers of a database that still serves after a
// failed sleep; a stop that failed part-way may have removed some of them.
func (p *Pool) restartWatchers(ctx context.Context, db Database, lease Lease, cause error) error {
	if p.cfg.AfterWake == nil {
		return errors.Join(cause, fmt.Errorf("%w: %s", ErrWatchersStopped, db.ProjectID))
	}
	if err := p.afterWake(context.WithoutCancel(ctx), db, lease); err != nil {
		return errors.Join(cause, watchersStopped(db, err))
	}
	return cause
}

func (p *Pool) undoBackupSuspend(ctx context.Context, db Database, cause error) error {
	if err := p.cfg.Steps.SetBackupsSuspended(context.WithoutCancel(ctx), db.Namespace, db.ProjectID, false); err != nil {
		return errors.Join(cause, fmt.Errorf("restore nightly backup: %w", err))
	}
	return cause
}

func (p *Pool) warm(ctx context.Context, db Database, lease Lease) error {
	active, err := p.cfg.Active(ctx, db.ProjectID)
	if err != nil {
		return fmt.Errorf("read the status of project %s: %w", db.ProjectID, err)
	}
	if !active {
		return fmt.Errorf("%w: project %s is not active, its owner paused or is deleting it", ErrNotPoolDatabase, db.ProjectID)
	}
	state, err := p.cfg.Steps.Cluster(ctx, db.Namespace, db.Cluster)
	if err != nil {
		return err
	}
	if !state.Hibernated || !state.Fenced {
		return fmt.Errorf("%w: warm needs a cold database, %s is %+v", ErrNotPoolDatabase, db.Cluster, state)
	}
	err = p.startFencedPod(ctx, db, lease)
	if err == nil {
		err = p.wait(ctx, lease, "the fenced pod to keep postgres stopped", p.cfg.Timeouts.Stop, p.stopped(db))
	}
	if err == nil {
		err = p.shrink(ctx, db, lease)
	}
	if err != nil {
		return p.rehibernate(ctx, db, lease, err)
	}
	return nil
}

// rehibernate takes back the pod of a warm that failed part-way. Left, it would
// hold its full sold size while the planner counts it warm, and the next pass
// would not shrink it: warm starts only from a hibernated database. Under a
// lost lease the Writer refuses this too, and the later holder owns the disk.
func (p *Pool) rehibernate(ctx context.Context, db Database, lease Lease, cause error) error {
	if err := p.cfg.Steps.SetHibernation(context.WithoutCancel(ctx), lease, db.Cluster, true); err != nil {
		return errors.Join(cause, fmt.Errorf("hibernate %s again: %w", db.Cluster, err))
	}
	return cause
}

func (p *Pool) cool(ctx context.Context, db Database, lease Lease) error {
	state, err := p.cfg.Steps.Cluster(ctx, db.Namespace, db.Cluster)
	if err != nil {
		return err
	}
	if !state.Fenced {
		return fmt.Errorf("%w: cool needs a fenced database, %s is %+v", ErrNotPoolDatabase, db.Cluster, state)
	}
	return p.removePod(ctx, db, lease)
}

// removePod hibernates the fenced database and waits for its pod to go.
func (p *Pool) removePod(ctx context.Context, db Database, lease Lease) error {
	if err := p.cfg.Steps.SetHibernation(ctx, lease, db.Cluster, true); err != nil {
		return err
	}
	return p.wait(ctx, lease, "the pod to go", p.cfg.Timeouts.Stop, func(ctx context.Context) (bool, error) {
		pod, err := p.cfg.Steps.Pod(ctx, db.Namespace, db.Pod)
		return !pod.Exists, err
	})
}

// startFencedPod lifts hibernation on a fenced database: CNPG creates its pod
// at the Cluster's (sold) size, and the pod starts fenced.
func (p *Pool) startFencedPod(ctx context.Context, db Database, lease Lease) error {
	if err := p.cfg.Steps.SetHibernation(ctx, lease, db.Cluster, false); err != nil {
		return err
	}
	return p.wait(ctx, lease, "the pod to start", p.cfg.Timeouts.Start, func(ctx context.Context) (bool, error) {
		pod, err := p.cfg.Steps.Pod(ctx, db.Namespace, db.Pod)
		return pod.Running, err
	})
}

func (p *Pool) shrink(ctx context.Context, db Database, lease Lease) error {
	warm := Size{CPUMilli: min(p.cfg.Warm.CPUMilli, db.Sold.CPUMilli), MemBytes: min(p.cfg.Warm.MemBytes, db.Sold.MemBytes)}
	return p.resizeTo(ctx, db, lease, warm)
}

// resizeTo resizes the pod in place and waits until the kubelet applied the size.
func (p *Pool) resizeTo(ctx context.Context, db Database, lease Lease, size Size) error {
	if err := p.cfg.Steps.Resize(ctx, lease, db.Pod, size); err != nil {
		return err
	}
	return p.wait(ctx, lease, "the kubelet to apply the size", p.cfg.Timeouts.Resize, func(ctx context.Context) (bool, error) {
		pod, err := p.cfg.Steps.Pod(ctx, db.Namespace, db.Pod)
		if err != nil {
			return false, err
		}
		if pod.Infeasible {
			return false, fmt.Errorf("%w: %s at %+v", ErrResizeInfeasible, db.Pod, size)
		}
		return pod.Holds(size), nil
	})
}

// stopped: Postgres is gone and the kubelet has noticed. Its readiness lags by
// up to a probe period, and a wake must not trust a Ready left from before.
func (p *Pool) stopped(db Database) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		down, err := p.cfg.Steps.PostgresStopped(ctx, db.Namespace, db.Pod)
		if err != nil || !down {
			return false, err
		}
		pod, err := p.cfg.Steps.Pod(ctx, db.Namespace, db.Pod)
		return !pod.Ready, err
	}
}

// wake: once the server has room, a cold database gets its pod back (fenced,
// at full size), then the pod is grown to its sold size and the kubelet must
// report that size applied before the fence lifts. The disk is checked again
// right before the fence lifts, and the pod stamped, so no other pod holds it
// and no stale holder can shrink the pod that now serves.
func (p *Pool) wake(ctx context.Context, db Database, lease Lease) error {
	state, err := p.cfg.Steps.Cluster(ctx, db.Namespace, db.Cluster)
	if err != nil {
		return err
	}
	if !state.Fenced {
		return fmt.Errorf("%w: wake needs a sleeping serverless database, %s is %+v", ErrNotPoolDatabase, db.Cluster, state)
	}
	target, err := p.growToSold(ctx, db, lease, state)
	if err != nil {
		return err
	}
	if err := p.cfg.Attacher.Attach(ctx, lease, target); err != nil {
		return err
	}
	if err := p.cfg.Steps.StampPod(ctx, lease, db.Pod); err != nil {
		return err
	}
	if err := p.cfg.Steps.SetFence(ctx, lease, db, false, p.cfg.Now()); err != nil {
		return err
	}
	return p.serve(ctx, db, lease)
}

// growToSold holds the server's turn from the room check until the kubelet
// applied the sold size: the pod back (a cold database), the disk checked, the grow.
func (p *Pool) growToSold(ctx context.Context, db Database, lease Lease, state ClusterState) (Target, error) {
	release, err := p.reserveRoom(ctx, db)
	if err != nil {
		return Target{}, err
	}
	defer release()
	if state.Hibernated {
		if err := p.startFencedPod(ctx, db, lease); err != nil {
			return Target{}, err
		}
	}
	target, err := p.target(ctx, db)
	if err != nil {
		return Target{}, err
	}
	if err := p.cfg.Attacher.Attach(ctx, lease, target); err != nil {
		return Target{}, err
	}
	return target, p.resizeTo(ctx, db, lease, db.Sold)
}

func (p *Pool) reserveRoom(ctx context.Context, db Database) (func(), error) {
	if p.cfg.Room == nil {
		return func() {}, nil
	}
	pod, err := p.cfg.Steps.Pod(ctx, db.Namespace, db.Pod)
	if err != nil {
		return nil, err
	}
	return p.cfg.Room.Reserve(ctx, db, pod)
}

// serve waits for Postgres on the pod.
func (p *Pool) serve(ctx context.Context, db Database, lease Lease) error {
	return p.wait(ctx, lease, "postgres to serve", p.cfg.Timeouts.Ready, func(ctx context.Context) (bool, error) {
		pod, err := p.cfg.Steps.Pod(ctx, db.Namespace, db.Pod)
		return pod.Ready, err
	})
}

// afterWake runs AfterWake while the disk lease is kept: the restart waits for a
// busy project for as long as the lease's TTL, so the lease is renewed every poll
// until it is done. A lease that cannot be renewed cancels the restart, as in
// wait: someone else may hold the disk.
func (p *Pool) afterWake(ctx context.Context, db Database, lease Lease) error {
	running, cancel := context.WithCancel(ctx)
	defer cancel()
	lost := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		p.renewUntilDone(running, cancel, lease, lost)
	}()
	err := p.cfg.AfterWake(running, db)
	cancel()
	<-finished
	select {
	case renewErr := <-lost:
		return errors.Join(err, fmt.Errorf("renew the lease during the watcher restart: %w", renewErr))
	default:
		return err
	}
}

// renewUntilDone renews the lease every poll until running ends. A real renewal
// failure is sent to lost and cancels the restart; only a cancellation caused by
// the restart ending lost nothing, so it is not reported.
func (p *Pool) renewUntilDone(running context.Context, cancel context.CancelFunc, lease Lease, lost chan<- error) {
	ticker := time.NewTicker(p.cfg.Timeouts.Poll)
	defer ticker.Stop()
	for {
		select {
		case <-running.Done():
			return
		case <-ticker.C:
			err := p.cfg.Leases.Renew(running, lease)
			if err == nil {
				continue
			}
			if !(errors.Is(err, context.Canceled) && running.Err() != nil) {
				lost <- err
				cancel()
			}
			return
		}
	}
}

func (p *Pool) target(ctx context.Context, db Database) (Target, error) {
	pod, err := p.cfg.Steps.Pod(ctx, db.Namespace, db.Pod)
	if err != nil {
		return Target{}, err
	}
	if !pod.Exists || pod.Node == "" {
		return Target{}, fmt.Errorf("%w: %s has no scheduled pod", ErrNotMounted, db.Pod)
	}
	return Target{Node: pod.Node, Namespace: db.Namespace, Pod: db.Pod}, nil
}

// wait checks until it holds, looking again when the pod changes and at least
// every poll, and renewing the lease in between. A lease that cannot be renewed
// stops the sequence: someone else may hold the disk.
func (p *Pool) wait(ctx context.Context, lease Lease, what string, timeout time.Duration, check func(context.Context) (bool, error)) error {
	deadline := p.cfg.Now().Add(timeout)
	var changes <-chan struct{}
	stop := func() {}
	defer func() { stop() }()
	for watching := false; ; {
		done, err := check(ctx)
		if err != nil {
			return fmt.Errorf("wait for %s: %w", what, err)
		}
		if done {
			return nil
		}
		if !p.cfg.Now().Before(deadline) {
			return fmt.Errorf("%w: %s after %v", ErrStepTimeout, what, timeout)
		}
		if err := p.cfg.Leases.Renew(ctx, lease); err != nil {
			return fmt.Errorf("wait for %s: %w", what, err)
		}
		// Watched only once there is something to wait for; the watch opens
		// with the pod as it is, so nothing between check and watch is missed.
		if !watching {
			changes, stop = p.cfg.Steps.PodChanges(ctx, lease.Disk.Namespace, lease.Disk.PVC)
			watching = true
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, open := <-changes:
			if !open {
				changes = nil
			}
		case <-time.After(p.cfg.Timeouts.Poll):
		}
	}
}

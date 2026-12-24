package warmpool

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ErrHeld is a sleep refused because an operation holds the database awake.
var ErrHeld = errors.New("warmpool: an operation holds the database awake")

const (
	forProject          = "%w: %s"
	readProjectsCluster = "read %s's cluster: %w"
)

// refuseHeld is asked under the disk's lease, before a sleep touches anything.
// A hold that cannot be read refuses too.
func (p *Pool) refuseHeld(ctx context.Context, db Database) error {
	held, err := p.cfg.Held(ctx, db.ProjectID)
	if err != nil {
		return fmt.Errorf("read the holds of project %s: %w", db.ProjectID, err)
	}
	if held {
		return fmt.Errorf(forProject, ErrHeld, db.ProjectID)
	}
	return nil
}

// KeepAwake wakes the database when it sleeps and reports whether it did. It
// looks under the disk's lease, so a sleep under way is never read as "awake".
// A project that is not active (paused, being deleted) is not woken: an
// operation that changes the status takes its hold first. The caller restarts
// the watchers, as a resume does.
func (p *Pool) KeepAwake(ctx context.Context, db Database) (bool, error) {
	woke := false
	err := p.run(ctx, ActionWake, db, func(ctx context.Context, db Database, lease Lease) error {
		state, err := p.cfg.Steps.Cluster(ctx, db.Namespace, db.Cluster)
		if err != nil || !state.Fenced {
			return err
		}
		if err := p.requireActive(ctx, db); err != nil {
			return err
		}
		woke = true
		return p.wake(ctx, db, lease, false)
	})
	return woke, err
}

// requireActive refuses a project whose stored status is not ACTIVE, or cannot be read.
func (p *Pool) requireActive(ctx context.Context, db Database) error {
	active, err := p.cfg.Active(ctx, db.ProjectID)
	if err != nil {
		return fmt.Errorf("read the status of project %s: %w", db.ProjectID, err)
	}
	if !active {
		return fmt.Errorf("%w: project %s is not active, its owner paused or is deleting it", ErrNotPoolDatabase, db.ProjectID)
	}
	return nil
}

// AwakeKeeper is the pool's half of a hold (Pool).
type AwakeKeeper interface {
	KeepAwake(ctx context.Context, db Database) (bool, error)
}

// KeeperConfig is what a Keeper acts through.
type KeeperConfig struct {
	Holds    storage.ServerlessHoldStore
	Pool     AwakeKeeper
	Clusters ClusterReader
	// TTL is how long a hold lasts unless renewed: a replica that dies frees it.
	TTL time.Duration
	// Wait bounds the wait for a sleep or wake under way, and for room; a wake
	// that has started is finished (the pool's own timeouts bound it).
	Wait time.Duration
	Poll time.Duration
	// Woken records a wake made here, so the database's route says awake.
	Woken func(ctx context.Context, db Database) error
}

// Keeper holds a serverless database awake for one operation on it (EXC-1164).
// The caller holds the project's lifecycle lease for as long as the hold.
type Keeper struct{ cfg KeeperConfig }

// NewKeeper returns the keeper.
func NewKeeper(cfg KeeperConfig) (*Keeper, error) {
	if cfg.Holds == nil || cfg.Pool == nil || cfg.Clusters == nil || cfg.TTL <= 0 || cfg.Wait <= 0 || cfg.Poll <= 0 {
		return nil, errors.New("warmpool: a keeper needs holds, a pool, clusters and its time bounds")
	}
	return &Keeper{cfg: cfg}, nil
}

// Hold keeps the project's database awake until release is called, waking it
// first when it sleeps. changed reports that it was woken, or that a sleep or
// wake was under way: either way its watchers need a restart. A database that
// is not serverless is left alone.
func (k *Keeper) Hold(ctx context.Context, namespace, cluster, projectID, owner string) (release func(), changed bool, err error) {
	db, pooled, err := k.pooled(ctx, namespace, cluster, projectID)
	if err != nil {
		return nil, false, err
	}
	if !pooled {
		return func() {}, false, nil
	}
	// Each holder has its own row: two of one operation do not end each other's.
	owner += "/" + uuid.NewString()
	// The hold first, the look after: a sleep that starts later reads it.
	if err := k.cfg.Holds.PutServerlessHold(ctx, projectID, owner, k.cfg.TTL); err != nil {
		return nil, false, fmt.Errorf("hold %s awake: %w", projectID, err)
	}
	release = k.renewing(ctx, projectID, owner)
	woke, waited, err := k.keepAwake(ctx, db)
	if err != nil {
		release()
		return nil, false, fmt.Errorf("hold %s awake: %w", projectID, err)
	}
	if woke && k.cfg.Woken != nil {
		// The database serves; the sleep pass settles a route left behind.
		if err := k.cfg.Woken(ctx, db); err != nil {
			log.Printf("WARN: serverless: record the wake of %s: %v", logsafe.Value(projectID), err)
		}
	}
	return release, woke || waited, nil
}

// pooled reads the database when the warm pool can put it to sleep.
func (k *Keeper) pooled(ctx context.Context, namespace, name, projectID string) (Database, bool, error) {
	cluster, err := k.cfg.Clusters.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, name)
	if err != nil {
		return Database{}, false, fmt.Errorf(readClusterError, name, err)
	}
	if cluster.GetLabels()[k8s.ServerlessLabel] != "true" && !k8s.ClusterWarmFenced(cluster) {
		return Database{}, false, nil
	}
	db, err := serverlessDatabase(ServerlessProject{ProjectID: projectID, Namespace: namespace, Cluster: name}, cluster)
	if err != nil {
		return Database{}, false, fmt.Errorf(readProjectsCluster, projectID, err)
	}
	return db, true, nil
}

// keepAwake waits out a sleep or wake that holds the disk, and a full server.
func (k *Keeper) keepAwake(ctx context.Context, db Database) (woke, waited bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, k.cfg.Wait)
	defer cancel()
	for {
		woke, err = k.cfg.Pool.KeepAwake(context.WithoutCancel(ctx), db)
		leased := errors.Is(err, storage.ErrWarmDiskLeased)
		if !leased && !errors.Is(err, ErrNoRoom) {
			return woke, waited, err
		}
		waited = waited || leased
		select {
		case <-ctx.Done():
			return false, waited, errors.Join(err, ctx.Err())
		case <-time.After(k.cfg.Poll):
		}
	}
}

// renewing keeps the hold until the returned release is called. A renewal that
// fails is tried again every Poll: the hold must be back as soon as the store is.
func (k *Keeper) renewing(ctx context.Context, projectID, owner string) func() {
	ctx = context.WithoutCancel(ctx)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		k.renew(ctx, projectID, owner, stop)
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-done
			if err := k.cfg.Holds.DeleteServerlessHold(ctx, projectID, owner); err != nil {
				log.Printf("WARN: serverless: release the hold of %s, it lapses on its own: %v", logsafe.Value(projectID), err)
			}
		})
	}
}

func (k *Keeper) renew(ctx context.Context, projectID, owner string, stop <-chan struct{}) {
	next := k.cfg.TTL / 3
	for {
		select {
		case <-stop:
			return
		case <-time.After(next):
		}
		next = k.cfg.TTL / 3
		if err := k.cfg.Holds.PutServerlessHold(ctx, projectID, owner, k.cfg.TTL); err != nil {
			log.Printf("ERROR: serverless: renew the hold of %s: %v", logsafe.Value(projectID), err)
			next = min(next, k.cfg.Poll)
		}
	}
}

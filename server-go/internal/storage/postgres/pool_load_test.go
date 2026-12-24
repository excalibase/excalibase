//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The load of one busy pod (EXC-916): 200 open Studio pages, every background
// loop's project listing, and at once one snapshot export, one project pause,
// a Pro project of five apps being stopped, two more pauses a second later, four function deploys, an app
// publish and a MySQL dump.
const (
	loadFor      = 12 * time.Second
	studioPages  = 200
	pageEvery    = 900 * time.Millisecond
	queriesEach  = 6
	sweepLoops   = 40
	sweepEvery   = time.Second
	stoppedApps  = 5
	holdFor      = 5 * time.Second
	loadProjects = 300
)

type poolLoad struct {
	requests, slow, failed   atomic.Int64
	slowest                  atomic.Int64
	lifecycleBusy, innerBusy atomic.Int64
}

// request is one Studio call: a handful of short reads on the main pool.
func (l *poolLoad) request(store *Store, projectID string) {
	start := time.Now()
	for range queriesEach {
		if _, err := store.FindByProjectID(projectID); err != nil {
			l.failed.Add(1)
		}
	}
	took := time.Since(start)
	l.requests.Add(1)
	if took > 500*time.Millisecond {
		l.slow.Add(1)
	}
	for {
		seen := l.slowest.Load()
		if int64(took) <= seen || l.slowest.CompareAndSwap(seen, int64(took)) {
			return
		}
	}
}

// queue takes a lock the way an operation that waits its turn does.
func queue(ctx context.Context, lock storage.LeaderLock, busy *atomic.Int64, run func()) {
	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	lease, err := storage.AcquireWait(waitCtx, lock, 100*time.Millisecond)
	if err != nil {
		busy.Add(1)
		return
	}
	defer func() { _ = lease.Release(context.WithoutCancel(ctx)) }()
	run()
}

// hold takes a lock the way an operation that does not queue does, and keeps it for the run of the operation.
func hold(ctx context.Context, lock storage.LeaderLock, busy *atomic.Int64, run func()) {
	lease, got, err := lock.Acquire(ctx)
	if errors.Is(err, storage.ErrPoolBusy) {
		busy.Add(1)
		return
	}
	if err != nil || !got {
		return
	}
	defer func() { _ = lease.Release(context.WithoutCancel(ctx)) }()
	run()
}

func every(ctx context.Context, wg *sync.WaitGroup, period, offset time.Duration, do func()) {
	wg.Go(func() {
		time.Sleep(offset)
		ticker := time.NewTicker(period)
		defer ticker.Stop()
		for {
			do()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

func (l *poolLoad) operations(ctx context.Context, wg *sync.WaitGroup, store *Store) {
	key := int64(1000)
	next := func() int64 { key++; return key }
	work := func() { time.Sleep(holdFor) }
	{ // a snapshot export
		id := next()
		wg.Go(func() { hold(ctx, store.LifecycleLock(id), &l.lifecycleBusy, work) })
	}
	{ // a pause: the lease, then a backup name
		id, name := next(), next()
		wg.Go(func() {
			hold(ctx, store.LifecycleLock(id), &l.lifecycleBusy, func() {
				queue(ctx, store.InnerLock(name), &l.innerBusy, func() { time.Sleep(100 * time.Millisecond) })
				time.Sleep(holdFor)
			})
		})
	}
	// A project stopped for deletion: its lease, then every app's at once.
	project := next()
	apps := make([]int64, stoppedApps)
	for i := range apps {
		apps[i] = next()
	}
	wg.Go(func() {
		hold(ctx, store.LifecycleLock(project), &l.lifecycleBusy, func() {
			var stops sync.WaitGroup
			for _, app := range apps {
				stops.Go(func() { queue(ctx, store.LifecycleLock(app), &l.lifecycleBusy, work) })
			}
			stops.Wait()
		})
	})
	for range 2 { // two more pauses, asked for while those run
		id := next()
		wg.Go(func() {
			time.Sleep(holdFor / 5)
			hold(ctx, store.LifecycleLock(id), &l.lifecycleBusy, func() {
				// the lease is all it takes
			})
		})
	}
	for range 6 { // four function deploys, a publish, a MySQL dump
		id := next()
		wg.Go(func() { queue(ctx, store.InnerLock(id), &l.innerBusy, work) })
	}
}

func runPoolLoad(t *testing.T, databaseURL string, mainPool int) *poolLoad {
	t.Helper()
	store, err := Open(databaseURL, mainPool, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	load := &poolLoad{}
	ctx, cancel := context.WithTimeout(context.Background(), loadFor)
	defer cancel()
	var wg sync.WaitGroup
	for page := range studioPages {
		id := fmt.Sprintf("load-%d", page%loadProjects)
		every(ctx, &wg, pageEvery, time.Duration(page)*pageEvery/studioPages, func() { load.request(store, id) })
	}
	for range sweepLoops {
		every(ctx, &wg, sweepEvery, 0, func() {
			if _, err := store.FindAll(); err != nil {
				load.failed.Add(1)
			}
		})
	}
	time.Sleep(time.Second)
	load.operations(context.Background(), &wg, store)
	wg.Wait()
	stats := store.DB().Stats()
	t.Logf("main pool %d: %d requests, %d over 500ms, slowest %s, %d failed; main waits %d totalling %s; busy: lifecycle %d, inner %d",
		mainPool, load.requests.Load(), load.slow.Load(), time.Duration(load.slowest.Load()).Round(time.Millisecond), load.failed.Load(),
		stats.WaitCount, stats.WaitDuration.Round(time.Millisecond), load.lifecycleBusy.Load(), load.innerBusy.Load())
	return load
}

// A pod at the default pool carries a busy hour without one lock pool saying it
// is busy. POOL_LOAD_MAIN measures another size without judging it.
func TestThePoolsCarryABusyPod(t *testing.T) {
	ownServer(t)
	seeded := testStore(t)
	for i := range loadProjects {
		seedUpgradeProject(t, seeded, fmt.Sprintf("load-%d", i), "17")
	}
	if raw := os.Getenv("POOL_LOAD_MAIN"); raw != "" {
		size, err := strconv.Atoi(raw)
		if err != nil {
			t.Fatal(err)
		}
		runPoolLoad(t, seeded.databaseURL, size)
		return
	}
	load := runPoolLoad(t, seeded.databaseURL, config.DefaultPlatformDBMaxConns)
	if busy := load.lifecycleBusy.Load() + load.innerBusy.Load(); busy > 0 {
		t.Errorf("%d operations were told a lock pool is busy", busy)
	}
	if load.failed.Load() > 0 {
		t.Errorf("%d reads failed", load.failed.Load())
	}
}

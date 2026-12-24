package main

import (
	"context"
	"errors"
	"log"
	"os"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
	"k8s.io/client-go/kubernetes"
)

const (
	// warmDiskLeaseTTL bounds how long a stalled holder keeps a disk: long enough
	// for one write, short enough that a crash frees the disk soon. Waits renew it.
	warmDiskLeaseTTL = 30 * time.Second
	// warmPoolLockID makes one replica run the pool's planner.
	warmPoolLockID int64 = 0x7761_726d_706f_0994
	// warmPoolInterval is how often the planner looks at every server.
	warmPoolInterval = time.Minute
	// warmPoolReservePods are pod slots per server the pool never takes.
	warmPoolReservePods = 10
)

// warmPodSize is what a warm pod shrinks to: above the idle instance manager's
// use (41 MB measured, EXC-994), so the shrink never OOM-kills it.
var warmPodSize = warmpool.Size{CPUMilli: 20, MemBytes: 128 << 20}

// warmPoolTimeouts bound the waits of a sleep or a wake. A fence set right after
// a wake waits out CNPG's ~20 s restart sleep, so stopping gets a minute.
var warmPoolTimeouts = warmpool.Timeouts{
	Poll: 500 * time.Millisecond, Stop: time.Minute, Start: 3 * time.Minute, Resize: time.Minute, Ready: time.Minute,
}

// errWarmPoolNeeds is what the boot says when the warm pool's collaborators are missing.
var errWarmPoolNeeds = errors.New("serverless warm pool: the platform store must keep disk leases and audit, the Kubernetes client must read claims and pods, and the watchers must restart after a wake")

const (
	// afterWakeProjectWait is how long a wake's watcher restart waits out another
	// operation on the project before it reports the watchers stopped.
	afterWakeProjectWait = 30 * time.Second
	afterWakeProjectPoll = time.Second
	// holdTTL is how long an operation's hold lasts unless renewed; holdWait
	// bounds its wait for a sleep or wake under way, a watcher restart included.
	holdTTL  = 2 * time.Minute
	holdWait = 3 * time.Minute
	holdPoll = time.Second
)

// newAwakeKeeper holds databases awake for operations on them (EXC-1164).
func newAwakeKeeper(store warmPoolStore, kube k8s.KubeClient, pool warmpool.AwakeKeeper, woken func(context.Context, warmpool.Database) error) (*warmpool.Keeper, error) {
	return warmpool.NewKeeper(warmpool.KeeperConfig{
		Holds: store, Pool: pool, Clusters: kube, TTL: holdTTL, Wait: holdWait, Poll: holdPoll, Woken: woken,
	})
}

// afterWakeRestart restarts the woken project's watchers by its id.
func afterWakeRestart(restart func(ctx context.Context, projectID string) error) func(context.Context, warmpool.Database) error {
	return func(ctx context.Context, db warmpool.Database) error { return restart(ctx, db.ProjectID) }
}

// watcherRestartAfterWake restarts the watchers the way a resume does, under the
// project's lease for a watcher restart (EXC-995).
func watcherRestartAfterWake(provSvc *service.ProvisioningService) func(context.Context, warmpool.Database) error {
	if provSvc == nil {
		return nil
	}
	return afterWakeRestart(service.WatcherRestartAfterWake(provSvc.HoldForWatcherRestart, provSvc.RestartReplication, afterWakeProjectWait, afterWakeProjectPoll))
}

// warmPoolParts are the warm pool (EXC-994): its disk fence, the attacher, the
// pool that sleeps and wakes databases, the loop that keeps the pool sized, and
// the leased hibernation switch a pause or resume of a pooled database uses.
type warmPoolParts struct {
	fence       *warmpool.Fence
	attacher    warmpool.Attacher
	pool        *warmpool.Pool
	loop        *warmpool.Loop
	hibernation *warmpool.Hibernation
	room        *warmpool.Room
	inspector   warmpool.DiskInspector
}

// warmPoolStore is what the pool needs of the platform store.
type warmPoolStore interface {
	storage.WarmDiskLeaseStore
	storage.InstanceStore
	storage.WakerRouteStore
	storage.ServerlessHoldStore
	warmpool.AuditLog
}

// warmPoolWanted: only a Kubernetes install whose chart named a way for clients to reach the waker.
func warmPoolWanted(cfg config.AppConfig) bool { return cfg.ServerlessOffered() }

// buildWarmPool returns nil while the pool is not wanted. Wanted, a missing
// collaborator refuses the boot rather than run a pool without its fence.
func buildWarmPool(cfg config.AppConfig, store warmPoolStore, kube k8s.KubeClient, leader warmpool.Leader, afterWake func(context.Context, warmpool.Database) error) (*warmPoolParts, error) {
	if !warmPoolWanted(cfg) {
		return nil, nil
	}
	reader, reads := kube.(interface{ Clientset() kubernetes.Interface })
	if store == nil || !reads || leader == nil || afterWake == nil {
		return nil, errWarmPoolNeeds
	}
	fence, err := warmpool.NewFence(store, warmDiskLeaseTTL)
	if err != nil {
		return nil, err
	}
	inspector := warmpool.NewKubeDiskInspector(reader.Clientset())
	attacher, err := warmpool.NewLocalDisk(inspector, fence)
	if err != nil {
		return nil, err
	}
	pods := warmpool.NewKubePods(reader.Clientset())
	writer, err := warmpool.NewWriter(fence, kube, pods)
	if err != nil {
		return nil, err
	}
	holder, err := os.Hostname()
	if err != nil || holder == "" {
		return nil, errors.New("serverless warm pool: this replica has no hostname to hold disk leases under")
	}
	room, err := warmpool.NewRoom(kube, inspector, cfg.CapacityHeadroomPercent)
	if err != nil {
		return nil, err
	}
	pool, err := buildPool(poolDeps{store: store, kube: kube, pods: pods, writer: writer, fence: fence, attacher: attacher, room: room, holder: holder, afterWake: afterWake})
	if err != nil {
		return nil, err
	}
	loop, err := buildPoolLoop(cfg, store, kube, inspector, pool, leader)
	if err != nil {
		return nil, err
	}
	hibernation, err := warmpool.NewHibernation(fence, writer, holder, pool)
	if err != nil {
		return nil, err
	}
	return &warmPoolParts{fence: fence, attacher: attacher, pool: pool, loop: loop, hibernation: hibernation, room: room, inspector: inspector}, nil
}

// gateHibernation hands the Postgres provisioner the leased hibernation switch,
// so a pause or resume of a pooled database cannot race the pool.
func gateHibernation(factory *provisioner.Factory, gate provisioner.WarmPoolGate) error {
	postgres, found := factory.Get(domain.PostgreSQL)
	gated, gateable := postgres.(interface {
		SetWarmPoolGate(provisioner.WarmPoolGate)
	})
	if !found || !gateable {
		return errors.New("serverless warm pool: no Kubernetes Postgres provisioner to route pause and resume through the pool")
	}
	gated.SetWarmPoolGate(gate)
	return nil
}

// poolDeps are what the pool is built from.
type poolDeps struct {
	store     warmPoolStore
	kube      k8s.KubeClient
	pods      warmpool.PodAPI
	writer    *warmpool.Writer
	fence     *warmpool.Fence
	attacher  warmpool.Attacher
	room      *warmpool.Room
	holder    string
	afterWake func(context.Context, warmpool.Database) error
}

func buildPool(deps poolDeps) (*warmpool.Pool, error) {
	// Stopping the watchers needs only the Kubernetes client, not a chart.
	steps, err := warmpool.NewKubeSteps(deps.writer, deps.kube, deps.pods, provisioner.NewPostgreSQLProvisioner(deps.kube, ""))
	if err != nil {
		return nil, err
	}
	return warmpool.NewPool(warmpool.PoolConfig{
		Leases: deps.fence, Attacher: deps.attacher, Steps: steps,
		Record: warmpool.NewAuditRecorder(deps.store, metrics.WarmPool{}, time.Now),
		Holder: deps.holder, Warm: warmPodSize, Timeouts: warmPoolTimeouts,
		Active: service.ProjectActive(deps.store), Held: deps.store.ServerlessHeld, AfterWake: deps.afterWake, Room: deps.room,
	})
}

func buildPoolLoop(cfg config.AppConfig, store warmPoolStore, kube k8s.KubeClient, inspector warmpool.DiskInspector, pool *warmpool.Pool, leader warmpool.Leader) (*warmpool.Loop, error) {
	source, err := warmpool.NewKubeSource(kube, service.ProjectNamespaces(store), service.ActiveProjectIDs(store), inspector)
	if err != nil {
		return nil, err
	}
	return warmpool.NewLoop(warmpool.LoopConfig{
		Pool: pool, Source: source, Capacity: kube, Leader: leader, Metrics: metrics.WarmPool{},
		Policy: warmpool.Policy{
			WarmCPUMilli: warmPodSize.CPUMilli, WarmMemBytes: warmPodSize.MemBytes, WakeSlots: 1,
			HeadroomPercent: cfg.CapacityHeadroomPercent, ReservePods: warmPoolReservePods,
		},
		Backoff: warmpool.Backoff{Base: 30 * time.Second, Max: 30 * time.Minute},
	})
}

// wireWarmPool builds the warm pool when it is wanted, starts its planner and
// the idle sleep on the leading replica, and returns the waker's handler and the engine's wake; a
// missing part stops the boot. Off, it builds nothing and returns nil.
func wireWarmPool(cfg config.AppConfig, sqlStore storage.PlatformStore, kube k8s.KubeClient, factory *provisioner.Factory, provSvc *service.ProvisioningService) (*handler.WakerHandler, *handler.ProjectWakeHandler) {
	if !warmPoolWanted(cfg) {
		return nil, nil
	}
	store, _ := sqlStore.(warmPoolStore)
	leader := service.NewLeadership(leaderLock(sqlStore, warmPoolLockID))
	parts, err := buildWarmPool(cfg, store, kube, leader, watcherRestartAfterWake(provSvc))
	if err != nil {
		log.Fatal(err)
	}
	if err := gateHibernation(factory, parts.hibernation); err != nil {
		log.Fatal(err)
	}
	if err := wireHeldBackupWaker(provSvc, kube, parts.hibernation); err != nil {
		log.Fatal(err)
	}
	waker, err := serverlessIfReachable(cfg, config.ServerlessWakerIngress(), store, kube, parts, leader)
	if err != nil {
		log.Fatal(err)
	}
	offerServerless(provSvc, parts.hibernation, waker != nil)
	if err := wireAwakeKeeper(provSvc, store, kube, parts.pool, waker); err != nil {
		log.Fatal(err)
	}
	parts.loop.Start(context.Background(), warmPoolInterval)
	if waker == nil {
		log.Print("serverless warm pool: on; the planner runs on the leading replica, the idle sleep is off")
		return nil, nil
	}
	parts.hibernation.OnWoken(waker.wake.RecordWake)
	waker.loop.Start(context.Background(), sleepPassInterval)
	log.Printf("serverless warm pool: on; the planner and the idle sleep (%d minutes) run on the leading replica", cfg.ServerlessIdleMinutes)
	return waker.handler, waker.projectWake
}

// offerServerless lets users choose serverless (EXC-996) once the pool, its sleep
// and a waker clients can reach are built: only then can a database that sleeps
// be woken. A platform without them never offers the choice.
func offerServerless(provSvc *service.ProvisioningService, sw service.ServerlessSwitch, wakerReachable bool) {
	if provSvc != nil && wakerReachable {
		provSvc.SetServerlessSwitch(sw)
	}
}

// wireAwakeKeeper gives the service its holds; with no waker there is no route to record a wake on.
func wireAwakeKeeper(provSvc *service.ProvisioningService, store warmPoolStore, kube k8s.KubeClient, pool warmpool.AwakeKeeper, waker *serverlessWaker) error {
	var woken func(context.Context, warmpool.Database) error
	if waker != nil {
		woken = waker.wake.RecordWake
	}
	keeper, err := newAwakeKeeper(store, kube, pool, woken)
	if err != nil {
		return err
	}
	if provSvc != nil {
		provSvc.SetAwakeHolder(keeper)
	}
	return nil
}

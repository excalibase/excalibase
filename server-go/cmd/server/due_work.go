package main

import (
	"context"
	"fmt"
	"log"
	"maps"
	"os"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The shared due-work table (EXC-424) is read and written by every replica, so
// it is kept current whether or not this process dispatches from it: flipping
// EXCALIBASE_DUE_WORK_ENABLED later then has nothing to catch up on.
const (
	dueWorkPoll      = 2 * time.Second
	dueWorkLease     = 2 * time.Minute
	dueWorkHeartbeat = 30 * time.Second
	// dueWorkSafety bounds how long work waits when a wake-up was lost; dueWorkIdle
	// is how often a project with no cron jobs is looked at.
	dueWorkSafety = 5 * time.Minute
	dueWorkIdle   = time.Hour
)

// legacyFunctionSweepRuns is whether the per-project function sweep runs: only
// until the due-work table takes over its work.
func legacyFunctionSweepRuns(cfg config.AppConfig) bool {
	return cfg.SchedulerEnabled && !cfg.DueWorkEnabled
}

// legacyBackupCronRuns is whether each replica's backup cron runs.
func legacyBackupCronRuns(cfg config.AppConfig) bool {
	return !cfg.DueWorkEnabled
}

// dueWorkStoreOf is the platform store's due-work table, nil for a store without one.
func dueWorkStoreOf(store any) storage.DueWorkStore {
	if due, ok := store.(storage.DueWorkStore); ok {
		return due
	}
	return nil
}

// dueNotifierOf wakes a project's row in the due-work table; nil without a table.
func dueNotifierOf(store any) handler.DueNotifier {
	due := dueWorkStoreOf(store)
	if due == nil {
		return nil
	}
	return func(ctx context.Context, kind, projectID string, at time.Time) error {
		return due.NotifyDueWork(ctx, kind, projectID, at, time.Now())
	}
}

// projectStateOf tells the due-work handlers what the platform knows of a
// project before a tenant database is opened.
func projectStateOf(instances storage.InstanceStore) func(context.Context, string) (duework.ProjectState, error) {
	return func(_ context.Context, projectID string) (duework.ProjectState, error) {
		inst, err := instances.FindByProjectID(projectID)
		switch {
		case err != nil:
			return duework.ProjectServable, err
		case inst == nil:
			return duework.ProjectGone, nil
		case inst.NoDatabase || inst.DBType == domain.MySQL:
			return duework.ProjectNoScheduler, nil
		case !domain.IsActive(inst.Status), inst.IsReadReplica():
			// A read replica's row waits: a promotion makes it a primary.
			return duework.ProjectPaused, nil
		}
		return duework.ProjectServable, nil
	}
}

type functionProjectLister interface {
	ProjectsWithFunctions(ctx context.Context) ([]string, error)
}

// startDueWork runs the dispatcher when the cutover switch is on, and returns
// its stop function. A switch that is on but cannot be wired stops the process
// rather than leaving scheduled work running nowhere.
func startDueWork(
	cfg config.AppConfig,
	sqlStore storage.PlatformStore,
	instances storage.InstanceStore,
	fnHandler *handler.FunctionHandler,
	projectDB *projectdb.Opener,
	backupHandler *handler.BackupHandler,
) func() {
	if !cfg.DueWorkEnabled {
		return func() {
			// off: the legacy sweeps run and there is nothing to stop.
		}
	}
	due := dueWorkStoreOf(sqlStore)
	if due == nil || instances == nil {
		log.Fatalf("due work: EXCALIBASE_DUE_WORK_ENABLED is on and the platform store has no due-work table")
	}
	handlers := map[string]duework.Handler{}
	sources := duework.Sources{Schedules: func(ctx context.Context) ([]domain.BackupSchedule, error) {
		return sqlStore.BackupSchedules().ListEnabledSchedules(ctx)
	}}
	if cfg.SchedulerEnabled {
		functionHandlers := functionDueHandlers(cfg, instances, fnHandler, projectDB, due)
		maps.Copy(handlers, map[string]duework.Handler{
			storage.DueFunctionTasks: duework.NewTaskHandler(functionHandlers),
			storage.DueFunctionCron:  duework.NewCronHandler(functionHandlers),
		})
		lister, ok := sqlStore.(functionProjectLister)
		if !ok {
			log.Fatalf("due work: the platform store cannot list the projects with functions")
		}
		sources.FunctionProjects = lister.ProjectsWithFunctions
	}
	if backupHandler != nil {
		maps.Copy(handlers, map[string]duework.Handler{
			storage.DueBackup: duework.NewBackupHandler(duework.BackupConfig{
				Schedules: sqlStore.BackupSchedules(), Backups: backupHandler.Service(),
			}),
		})
	}
	if err := duework.Backfill(context.Background(), due, sources, time.Now(), log.Default()); err != nil {
		log.Fatalf("due work: backfill: %v", err)
	}
	dispatcher := duework.New(duework.Config{
		Store: due, Owner: dueWorkOwner(), Handlers: handlers,
		Lease: dueWorkLease, Heartbeat: dueWorkHeartbeat, Concurrency: shareOfLimit(cfg.SchedulerGlobalConcurrency, cfg.ProvisioningReplicas),
	})
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		dispatcher.Run(ctx, dueWorkPoll)
	}()
	log.Printf("Due-work dispatcher started (kinds=%d, poll=%v)", len(handlers), dueWorkPoll)
	return func() {
		cancel()
		<-finished
	}
}

// functionDueHandlers wires the per-project function work to this replica's
// invoker, limits and tenant pools.
func functionDueHandlers(
	cfg config.AppConfig,
	instances storage.InstanceStore,
	fnHandler *handler.FunctionHandler,
	projectDB *projectdb.Opener,
	due storage.DueWorkStore,
) duework.HandlerConfig {
	if fnHandler == nil || projectDB == nil || fnHandler.SchedulerInvoker() == nil {
		log.Fatalf("due work: function scheduling is enabled and its invoker or project databases are not wired")
	}
	fanout := scheduler.NewFanout(scheduler.FanoutConfig{
		Projects:     projectDB.ServableProjectIDs,
		DB:           projectDB.OpenScheduler,
		Invoker:      fnHandler.SchedulerInvoker(),
		Functions:    fnHandler.SchedulerFunctions(),
		Limits:       schedulerLimits(cfg),
		PollInterval: cfg.SchedulerPollInterval,
		CronInterval: cfg.SchedulerCronInterval,
	})
	return duework.HandlerConfig{
		Sweeper: fanout,
		State:   projectStateOf(instances),
		Notify: func(ctx context.Context, kind, projectID string, at time.Time) error {
			return due.NotifyDueWork(ctx, kind, projectID, at, time.Now())
		},
		Safety: dueWorkSafety,
		Idle:   dueWorkIdle,
	}
}

// dueWorkOwner names this replica in the lease column.
func dueWorkOwner() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "replica"
	}
	return fmt.Sprintf("%s-%d-%d", host, os.Getpid(), time.Now().UnixNano())
}

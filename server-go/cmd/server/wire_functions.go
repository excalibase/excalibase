package main

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/bootstrap"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// functionCronLockID is the advisory lock the cron half of the function
// scheduler leads on. Cron enqueues are decided from last_enqueued_at, not
// claimed with a row lock, so two replicas walking the registry in the same
// minute would both insert; the task half needs no lock (FOR UPDATE SKIP
// LOCKED already keeps two workers off one row).
const functionCronLockID int64 = 0x6168_0acb_5c7a_11e6

// startFunctionScheduler boots the per-project sweep that drains deferred
// tasks and enqueues due cron jobs. Both live in each tenant's own database
// — the runtime writes them there — so the sweep walks every servable
// project rather than a single pool. An enabled scheduler that cannot be
// fully wired stops the process instead of running nothing.
func startFunctionScheduler(
	cfg config.AppConfig,
	sqlStore storage.PlatformStore,
	fnHandler *handler.FunctionHandler,
	projectDB *projectdb.Opener,
) *bootstrap.SchedulerHandles {
	boot := bootstrap.SchedulerBootConfig{
		Enabled:          legacyFunctionSweepRuns(cfg),
		PollInterval:     cfg.SchedulerPollInterval,
		CronPollInterval: cfg.SchedulerCronInterval,
		CronLeader:       service.NewLeadership(leaderLock(sqlStore, functionCronLockID)),
		Limits:           schedulerLimits(cfg),
	}
	if fnHandler != nil {
		boot.Invoker = fnHandler.SchedulerInvoker()
		boot.Functions = fnHandler.SchedulerFunctions()
	}
	if projectDB != nil {
		boot.Projects = projectDB.ServableProjectIDs
		boot.ProjectDB = projectDB.OpenScheduler
	}
	handles, err := bootstrap.StartScheduler(context.Background(), boot)
	if err != nil {
		log.Fatalf("function scheduler: %v", err)
	}
	if handles.Started() {
		log.Printf("Function scheduler started (poll=%v, cronPoll=%v)",
			cfg.SchedulerPollInterval, cfg.SchedulerCronInterval)
	} else {
		log.Println("Function scheduler disabled via EXCALIBASE_SCHEDULER_ENABLED")
	}
	return handles
}

// schedulerLimits carries the operator's bounds on tenant-written work into
// the sweep.
func schedulerLimits(cfg config.AppConfig) scheduler.Limits {
	perProject := cfg.SchedulerProjectConcurrency
	if !cfg.DueWorkEnabled {
		// Every replica sweeps every project; the due-work table instead leases a
		// project to one replica at a time.
		perProject = shareOfLimit(perProject, cfg.ProvisioningReplicas)
	}
	return scheduler.Limits{
		Batch:              cfg.SchedulerBatch,
		ProjectConcurrency: perProject,
		GlobalConcurrency:  shareOfLimit(cfg.SchedulerGlobalConcurrency, cfg.ProvisioningReplicas),
		MaxArgsBytes:       cfg.SchedulerMaxArgsBytes,
		MaxAttempts:        cfg.SchedulerMaxAttempts,
		CronMinInterval:    cfg.CronMinInterval,
		CronMaxJobs:        cfg.CronMaxJobsPerProject,
		ProjectTimeout:     cfg.SchedulerProjectTimeout,
		ClaimLease:         cfg.SchedulerClaimLease,
	}
}

// startFunctionReplayer boots the EXC-337 cold-start replay loop: it polls
// every project's Deno runtime and re-deploys the project's functions from
// the store whenever the runtime reports a new bootId (pod restart). Returns
// a stop function that blocks until the loop has exited. Disable with
// EXCALIBASE_FN_REPLAY_ENABLED=false; tune with EXCALIBASE_FN_REPLAY_POLL_MS.
func startFunctionReplayer(appCfg config.AppConfig, fnHandler *handler.FunctionHandler) func() {
	noop := func() {
		// nothing started, nothing to stop
	}
	if !appCfg.FnReplayEnabled {
		log.Println("Function replay disabled via EXCALIBASE_FN_REPLAY_ENABLED")
		return noop
	}
	cfg := edgefn.ReplayConfig{Interval: appCfg.FnReplayPollInterval}
	replayer, err := fnHandler.NewReplayer(cfg)
	if err != nil {
		log.Printf("WARN: function replay disabled: %v", err)
		return noop
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		replayer.Run(ctx)
	}()
	log.Printf("Function replay on runtime cold start enabled (poll every %s)", cfg.Interval)
	return func() {
		cancel()
		<-done
	}
}

// buildFunctionStore picks where tenant function source lives. Cloud mode uses
// the platform Postgres store: STORAGE_PATH is an emptyDir in the AIO chart, so
// the filesystem layout loses every tenant's code on pod restart, reschedule, or
// scale-to-zero (EXC-333). Self-hosted/dev keeps the filesystem store.
func buildFunctionStore(cfg config.AppConfig, sqlStore storage.PlatformStore) edgefn.Store {
	if cfg.IsCloud() {
		if pg, ok := sqlStore.(*pgstore.Store); ok {
			log.Println("Cloud mode: edge functions stored in platform Postgres")
			return edgefn.NewPostgresFunctionStore(pg.DB())
		}
		log.Println("WARN: cloud mode without a Postgres platform store — " +
			"edge functions fall back to STORAGE_PATH and will NOT survive a pod restart")
	}
	return edgefn.NewFunctionStore(cfg.StoragePath)
}

// buildFunctionHandler wires the edge-function handler with stores + runtime client.
func buildFunctionHandler(
	cfg config.AppConfig,
	vc vaultclient.VaultClient,
	store storage.InstanceStore,
	sqlStore storage.PlatformStore,
	k8sClient k8s.KubeClient,
	projectDB *projectdb.Opener,
	singleHostApps *dockerapps.Runtime,
) *handler.FunctionHandler {
	fnStore := buildFunctionStore(cfg, sqlStore)
	fnSecrets := edgefn.NewSecretsStore(vc)
	fnClient := edgefn.NewRuntimeClient(cfg.DenoRuntimeURL, cfg.DenoRuntimeSecret)
	fnHandler := handler.NewFunctionHandler(fnStore, fnSecrets, fnClient, store, sqlStore, cfg.PublicBaseURL)
	fnHandler.SetOrgGuard(newOrgGuard(cfg.ProvisioningReplicas, store, sqlStore))
	callShare := shareOfLimit(functionCallsPerSecond, cfg.ProvisioningReplicas)
	fnHandler.SetRateLimit(callShare, float64(callShare))
	fnHandler.SetContainerGate(newTrustGate(cfg, store, sqlStore))
	wireFunctionFreeLimits(cfg, fnHandler, store, sqlStore, egressCapsOf(cfg, sqlStore))
	if pg, ok := sqlStore.(*pgstore.Store); ok {
		fnHandler.SetRuntimeBudget(pg)
		// A function's deploy turn is a lease row, so two replicas cannot change one function at once (EXC-31).
		fnHandler.UseTurnStore(edgefn.NewPostgresTurnStore(pg.DB()))
		recordFunctionRuntimes(cfg, pg, fnStore)
	}
	// The same list the apps use: a customer's name may point at one of our servers.
	fnHandler.SetRuntimeExtraDeny(cfg.AppEgressExtraDenyCIDRs)
	if cfg.ProvisionerMode != singleHostMode {
		fnHandler.SetK8sClient(k8sClient, cfg.DenoRuntimeImage, cfg.DenoRuntimeSecret)
		fnHandler.SetRuntimeProvisioningURL(cfg.DenoProvisioningURL)
		fnHandler.SetRuntimeEdge(edgePeer(cfg))
		fnHandler.SetRuntimeCiliumFQDN(cfg.FunctionEgressByName())
		fnHandler.SetRuntimeClass(cfg.AppRuntimeClass)
		fnHandler.SetRuntimeRelease(k8s.ReleaseStamp{Install: cfg.ReleaseInstall, Revision: cfg.ReleaseRevision})
	} else {
		wireSingleHostFunctionRuntime(cfg, fnHandler, singleHostApps)
	}
	fnHandler.SetVault(vc)
	fnHandler.SetRevokedKeys(revokedKeyList(cfg, sqlStore))
	fnHandler.SetFeatures(cfg.Features())
	// Without this resolver a deploy stores the declared schema and never
	// applies it, and schema/apply answers 503 — the platform's own way of
	// opening a project database is the one wired here.
	if projectDB != nil {
		fnHandler.SetProjectDBFn(projectDB.Open)
		fnHandler.SetSchedulerDBFn(projectDB.OpenScheduler)
	}
	fnHandler.SetAutoMigrate(cfg.AutoMigrate)
	// EXC-11: end-user tokens must name this project in their aud claim.
	fnHandler.SetAudienceRequirement(cfg.JWTRequireAud, cfg.JWTAudPrefix)
	wireFunctionEgress(cfg, sqlStore, fnHandler)
	// Public functions answer browsers from the project's own CORS allowlist;
	// without the store no origin is granted.
	if corsStore, ok := sqlStore.(storage.ProjectCorsStore); ok {
		fnHandler.SetCorsStore(corsStore)
	} else {
		log.Println("WARN: no Postgres platform store — browsers get no CORS grant for project functions")
	}
	return fnHandler
}

// wireFunctionEgress attaches the per-project outbound allowlist store and the
// operator default list (EXC-348). The store is the platform Postgres in every
// mode; a malformed EXCALIBASE_FN_EGRESS_DEFAULT_HOSTS stops the server rather
// than silently widening (or narrowing) every project's egress.
func wireFunctionEgress(cfg config.AppConfig, sqlStore storage.PlatformStore, fnHandler *handler.FunctionHandler) {
	if pg, ok := sqlStore.(*pgstore.Store); ok {
		fnHandler.SetEgressStore(edgefn.NewPostgresEgressStore(pg.DB()))
	} else {
		log.Println("WARN: no Postgres platform store — the edge-function egress allowlist API is unavailable")
	}
	defaults, err := edgefn.ParseEgressHostList(cfg.FnEgressDefaultHosts)
	if err != nil {
		log.Fatalf("EXCALIBASE_FN_EGRESS_DEFAULT_HOSTS: %v", err)
	}
	if len(defaults) > 0 {
		log.Printf("Edge functions: operator egress default = %v", defaults)
	}
	fnHandler.SetEgressDefaults(defaults)
}

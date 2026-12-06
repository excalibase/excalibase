package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/adminaccess"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abusetriage"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/advisors"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/bootstrap"
	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/dbid"
	"github.com/excalibase/provisioning-poc/internal/docbrowser"
	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/endusers"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/imagedigest"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/mcpserver"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/natsauth"
	"github.com/excalibase/provisioning-poc/internal/objectcreds"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/permissions"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/readiness"
	"github.com/excalibase/provisioning-poc/internal/requestmetrics"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/sdkkeys"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/excalibase/provisioning-poc/internal/studiooauth"
	"github.com/excalibase/provisioning-poc/internal/trust"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/excalibase/provisioning-poc/internal/wiring"
	"github.com/excalibase/provisioning-poc/pkg/kmsseal"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/nats-io/nats.go"
)

func main() {
	if handleCLIArgs() {
		return
	}
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		log.Fatalf("invalid configuration: %v", err)
	}
	log.Printf("deployment mode: %s", cfg.DeploymentMode)
	unseal, err := config.LoadVaultUnseal()
	if err == nil {
		err = unseal.CheckDeployment(cfg.ProvisionerMode, cfg.VaultURL)
	}
	if err != nil {
		log.Fatalf("vault unseal configuration: %v", err)
	}
	cfg.VaultUnseal = unseal
	runServer(cfg)
}

// handleCLIArgs processes CLI subcommands. Returns true if a subcommand was handled.
func handleCLIArgs() bool {
	if len(os.Args) <= 1 {
		return false
	}
	switch os.Args[1] {
	case "reset-password":
		resetPasswordCLI()
		return true
	case "recover-instances":
		recoverInstancesCLI()
		return true
	case "vault":
		vaultCLI()
		return true
	case "trust-backfill":
		trustBackfillCLI()
		return true
	case "migrate":
		migrateCLI()
		return true
	case "tenants":
		os.Exit(tenantsCLI(os.Args[2:]))
	case "help", "--help", "-h":
		printHelp()
		return true
	}
	return false
}

// printHelp prints CLI usage information.
func printHelp() {
	fmt.Print(helpText())
}

func helpText() string {
	return `Usage: excalibase-server [command]

Commands:
  (none)              Start the HTTP server
  reset-password      Reset admin password (vault-gated)
  tenants             status | recreate <container|--all>: tenant containers holding NET_RAW (single host)
  recover-instances   Re-discover K8s clusters into SQLite (vault-gated)
  vault status        Show whether the running server's vault is sealed
  vault unseal        Unseal the running server's vault (prompts for the key)
  migrate             Run the platform migrations and exit (the pre-upgrade Job; exit 1 on failure)
  trust-backfill      Make accounts created before TRUST_GRANDFATHER_BEFORE full (vault-gated; run before FEATURE_LIMITEDTRIAL)
  help                Show this help
`
}

// checkListenerConfig stops the boot on a cookie, listener, admin host or runtime-image setting that cannot work.
func checkListenerConfig(cfg config.AppConfig) {
	if err := cfg.CheckStudioURL(); err != nil {
		log.Fatal(err)
	}
	warnings, err := cfg.CheckCookieIsolation()
	if err != nil {
		log.Fatal(err)
	}
	for _, warning := range warnings {
		log.Printf("WARN: %s", warning)
	}
	auth.UseInsecureCookies(cfg.InsecureCookies)
	if err := cfg.CheckPublicListener(); err != nil {
		log.Fatal(err)
	}
	if err := cfg.CheckAdminHost(); err != nil {
		log.Fatal(err)
	}
	if cfg.AdminConsoleDisabled() {
		log.Println("WARN: ADMIN_HOST is not set: the admin console is off, every /api/admin route except service accounts answers 404")
	}
	if err := runtimeSettingsError(cfg); err != nil {
		log.Fatal(err)
	}
}

// runtimeSettingsError is the first function-runtime or abuse-triage setting that cannot work.
func runtimeSettingsError(cfg config.AppConfig) error {
	if err := cfg.CheckDenoRuntimeImage(); err != nil {
		return err
	}
	if err := cfg.CheckDenoProvisioningURL(); err != nil {
		return err
	}
	return triageKeyError(cfg)
}

// checkBootPolicy stops the boot on a trust, credits or measurement setting that cannot work.
func checkBootPolicy(cfg config.AppConfig, sqlStore storage.PlatformStore) {
	if err := bootPolicyError(cfg, sqlStore); err != nil {
		log.Fatal(err)
	}
}

// bootPolicyError is the first trust, blocked-address, credits or measurement setting that cannot work.
func bootPolicyError(cfg config.AppConfig, sqlStore storage.PlatformStore) error {
	if err := trustBackfillCheck(cfg, sqlStore); err != nil {
		return err
	}
	if err := cfg.CheckDBGuard(); err != nil {
		return err
	}
	if err := cfg.CheckDBGuardAuto(); err != nil {
		return err
	}
	if err := cfg.CheckDBIPv6(); err != nil {
		return err
	}
	if err := cfg.CheckMultiDatabase(); err != nil {
		return err
	}
	if err := creditsBootCheck(cfg); err != nil {
		return err
	}
	return measurementFlagsError(netMeterOn(cfg), behaviourReviewOn(cfg))
}

// verifyHostingRuntime refuses to start when app hosting or custom domains cannot work.
func verifyHostingRuntime(cfg config.AppConfig, k8sClient k8s.KubeClient) {
	if err := verifyAppRuntime(context.Background(), cfg, k8sClient); err != nil {
		log.Fatalf("app hosting: %v", err)
	}
	if err := verifyAppDomainIssuer(context.Background(), cfg, k8sClient); err != nil {
		log.Fatalf("custom domains: %v", err)
	}
}

// runServer initialises all dependencies and starts the HTTP server.
func runServer(cfg config.AppConfig) {
	checkListenerConfig(cfg)
	sqlStore := buildPlatformStore(cfg)
	defer sqlStore.Close()
	checkBootPolicy(cfg, sqlStore)
	budgetGate := wirePlanBudget(cfg, sqlStore)
	wireOverBudgetMail(cfg, sqlStore, budgetGate, buildEmailSender(cfg))

	// Use platform store as InstanceStore (same interface)
	var store storage.InstanceStore = sqlStore

	pgStore, err := buildParameterGroupStore(sqlStore)
	if err != nil {
		log.Fatalf("parameter-group store: %v", err)
	}
	migrationHistory, err := buildMigrationHistory(context.Background(), cfg, sqlStore)
	if err != nil {
		log.Fatalf("migration history: %v", err)
	}

	vc, localVault, unsealKMS, vaultCleanup := buildVault(cfg, sqlStore)
	defer vaultCleanup()

	bootstrapDefaultOrgIfNeeded(cfg, sqlStore)

	k8sClient := buildK8sClient(cfg)
	storageBudget, err := buildStorageBudget(cfg, k8sClient)
	if err != nil {
		log.Fatalf("storage budget: %v", err)
	}
	if err := verifyTenantStorage(context.Background(), cfg, k8sClient, storageBudget); err != nil {
		log.Fatalf("tenant storage: %v", err)
	}
	holdClientToBudget(k8sClient, storageBudget)
	shareReplicaLocks(sqlStore, storageBudget)
	startStorageMetrics(context.Background(), storageBudget)
	verifyHostingRuntime(cfg, k8sClient)
	factory, dockerClientRef := buildProvisionerFactory(cfg, k8sClient, sqlStore)
	warnTenantsHoldingNetRaw(dockerClientRef)
	singleHostApps, err := buildSingleHostAppRuntime(context.Background(), cfg, dockerClientRef, store)
	if err != nil {
		log.Fatalf("app hosting: %v", err)
	}
	startSingleHostReconcile(singleHostApps)
	startEgressLimitWatcher(cfg, singleHostApps)

	// One way to reach a tenant database, shared by the schema migrator,
	// the cron sync and the scheduler sweep.
	projectDB := projectdb.NewOpener(store, vc, projectdb.OverridesFromEnv(), projectdb.PoolLimits{
		MaxOpenConns:     cfg.ProjectDBMaxOpenConns,
		MaxPools:         cfg.ProjectDBMaxPools,
		StatementTimeout: cfg.ProjectDBStatementTimeout,
		LockTimeout:      cfg.ProjectDBLockTimeout,
	})
	defer projectDB.Close()

	fnHandler := buildFunctionHandler(cfg, vc, store, sqlStore, k8sClient, projectDB, singleHostApps)

	provSvc, lifecycleClaimer := buildProvisioningService(provisioningServiceArgs{
		cfg: cfg, store: store, sqlStore: sqlStore, factory: factory, k8sClient: k8sClient, vc: vc,
		dockerClientRef: dockerClientRef, migrationHistory: migrationHistory,
	})
	// Function invocation caches "is this project live" for a few seconds so
	// it does not read the platform database per request; this tells it the
	// moment a project is claimed for teardown.
	provSvc.AddDeletionObserver(fnHandler)
	provSvc.SetStorageBudget(storageBudget)
	wireReplicaBuilder(cfg, provSvc, k8sClient)
	// A project claimed for teardown must not keep an open pool on a database
	// that is going away.
	provSvc.AddDeletionObserver(projectDB)
	provSvc.AddCredentialObserver(projectDB)

	deps := buildHandlerDeps(handlerDepsArgs{
		cfg:              cfg,
		store:            store,
		sqlStore:         sqlStore,
		k8sClient:        k8sClient,
		vc:               vc,
		localVault:       localVault,
		unsealKMS:        unsealKMS,
		provSvc:          provSvc,
		pgStore:          pgStore,
		migrationHistory: migrationHistory,
		dockerClient:     dockerClientRef,
		claimer:          lifecycleClaimer,
		budget:           storageBudget,
		projectDB:        projectDB,
		singleHostApps:   singleHostApps,
	})
	deps.fnHandler = fnHandler
	deps.ready = newReadiness(cfg, sqlStore, localVault)
	deps.streams = newStreamGate()
	// The schema browser holds one connection per project for ten minutes.
	// An open session stops the tenant's Postgres shutting down, so the pod
	// survives, the namespace will not terminate, and the teardown times out
	// waiting for it (EXC-431).
	provSvc.AddDeletionObserver(deps.schemaHandler)
	provSvc.AddCredentialObserver(deps.schemaHandler)
	wireDocumentDBInstalled(cfg, provSvc, deps.backupHandler)
	wireDocumentPermissions(provSvc, deps.permissionHandler, sqlStore.Permissions())

	// How a customer reaches their database from outside the cluster
	// (EXC-410). Nil when the platform offers no public endpoints, and
	// every caller then carries no endpoint step at all.
	dbEndpointSvc := buildDBEndpointService(cfg, sqlStore, store, k8sClient, lifecycleClaimer)
	var dbEndpoints service.PublicEndpointReconciler
	if dbEndpointSvc != nil {
		// The read address (EXC-666) wraps the endpoint so the lifecycle takes it along.
		readStore, _ := sqlStore.(storage.DatabaseReadAddressStore)
		withReadAddress := service.NewDBReadAddressService(dbEndpointSvc, readStore, cfg.Features())
		withReadAddress.UseReaderLogins(provSvc)
		dbEndpoints = withReadAddress
		deps.provHandler.SetDBEndpointService(withReadAddress)
		deps.dbAllowListHandler.SetAPI(dbEndpointSvc)
		deps.dbBansHandler.SetAPI(dbEndpointSvc)
		stopBanSweep := startBanSweeper(sqlStore, dbEndpointSvc)
		defer stopBanSweep()
		stopAutoBan := startAutoBan(cfg, sqlStore, dbEndpointSvc, k8sClient)
		defer stopAutoBan()
		deps.dbReadAddressHandler.SetAPI(withReadAddress)
		provSvc.SetPublicEndpointReconciler(withReadAddress)
		wireDBIsolation(cfg, deps, sqlStore, dbEndpointSvc, withReadAddress)
		wireDBIPv6(cfg, sqlStore, dbEndpointSvc)
		deps.suspensions.AddServingSteps(service.NewSuspendedEndpoints(store, withReadAddress, newOrgGuard(store, sqlStore), lifecycleClaimer))
	}
	if singleHostEndpoints := buildSingleHostEndpoints(cfg, store, dockerClientRef); singleHostEndpoints != nil {
		deps.provHandler.SetDBEndpointService(singleHostEndpoints)
		deps.dbAllowListHandler.SetAPI(singleHostEndpoints)
		deps.dbBansHandler.SetAPI(singleHostEndpoints)
		deps.dbReadAddressHandler.SetAPI(singleHostEndpoints)
		// The host publishes the port when it creates the container, so a
		// suspension stops the container to close it, as it withdraws the Service on Kubernetes.
		deps.suspensions.AddServingSteps(service.NewSuspendedEndpoints(store, singleHostEndpoints, newOrgGuard(store, sqlStore), lifecycleClaimer))
	}

	suspensionCatchUp := newSuspensionCatchUp(deps.suspensions)
	policyPub, err := service.NewPolicyChangePublisher(cfg.NatsURL, suspensionCatchUp.options(provisioningNatsOptions(cfg))...)
	if err != nil {
		log.Printf("WARN: policy change publisher: %v", err)
	} else {
		defer policyPub.Close()
		// Permission writes evict the document the engine caches (EXC-370).
		deps.permissionHandler.SetPublisher(policyPub)
		// DDL reshapes the schema the engine caches for thirty minutes, so it
		// rides the same subject (EXC-437).
		deps.schemaHandler.SetPublisher(policyPub)
		provSvc.SetProjectEventPublisher(policyPub)
		// A suspension is announced the same way, and retried until the bus takes
		// it: the engine and auth cache a project for up to an hour (EXC-845).
		suspensionAnnouncer := service.NewDefaultSuspensionAnnouncer(policyPub)
		defer suspensionAnnouncer.Close()
		deps.suspensions.SetAnnouncer(suspensionAnnouncer)
		suspensionCatchUp.ready()
		if deps.adminSigningKeys != nil {
			// A rotation tells every auth pod to reload at once (EXC-17).
			deps.adminSigningKeys.WithNotify(policyPub.PublishSigningKeysChanged)
		}
	}
	defer suspensionCatchUp.stop()
	defer deps.stopMetricsHistory()

	scheduler, schedulerStop := startBackupScheduler(cfg, sqlStore, deps.backupHandler)
	defer schedulerStop()
	wireBackupScheduler(deps.backupHandler, provSvc, scheduler)

	fnSchedHandles := startFunctionScheduler(cfg, sqlStore, fnHandler, projectDB)
	defer fnSchedHandles.Stop()
	fnHandler.SetDueNotifier(dueNotifierOf(sqlStore))
	defer startDueWork(cfg, sqlStore, store, fnHandler, projectDB, deps.backupHandler)()

	// Runtimes made before the sandbox class was required move into it now,
	// in the background: a cluster that cannot offer it fails functions, never boot.
	go fnHandler.ReconcileRuntimes(context.Background())
	stopReplayer := startFunctionReplayer(cfg, fnHandler)
	defer stopReplayer()

	// Wire pause/resume — backup must run before pause, so PauseService
	// depends on the BackupService that backupHandler exposes.
	pausers, enginePausers := buildPausers(cfg, factory)
	var pauseSvc *service.PauseService
	if len(pausers) > 0 {
		pauseSvc = service.NewPauseService(service.PauseServiceConfig{
			Instances:     store,
			Pausers:       pausers,
			EnginePausers: enginePausers,
			Backups:       deps.backupHandler.Service(),
			// A resume puts the CDC watcher back only after the primary is
			// serving; the control plane holds its credentials (EXC-363).
			Replication: provSvc,
			Poller:      service.NewPausePoller(cfg.PauseTimeout),
			// The same per-project lease deletion takes, so one project is
			// only ever under one lifecycle operation at a time (EXC-403).
			Claimer: lifecycleClaimer,
			// A paused project has no public Service and refuses
			// connections; a resume brings it back on the same port.
			Endpoints: dbEndpoints,
		})
		// A paused project's database is down for as long as it stays paused;
		// its pool must not keep connections open against it.
		if k8sClient != nil {
			pauseSvc.SetPodSlots(k8sClient)
		}
		pauseSvc.AddStatusObserver(projectDB)
		pauseSvc.AddStatusObserver(deps.schemaHandler)
		pauseSvc.SetOrgGuard(newOrgGuard(store, sqlStore))
		pauseSvc.SetFeatures(cfg.Features())
		deps.provHandler.SetPauseService(pauseSvc)
		deps.provHandler.SetInstanceStore(store)
		// DELETE stops a project with the same pause before its grace period.
		provSvc.SetDeletionPauser(pauseSvc)
	}
	stopDeletionSweep := startDeletionSweeper(cfg, sqlStore, provSvc, deps.backupHandler.Service())
	defer stopDeletionSweep()
	// A retry that keeps failing is handed to the platform admins (EXC-873).
	retryEscalator := newRetryEscalator(cfg, cfg.Features(), deps.alerts, adminAlertNotifier(cfg, sqlStore, deps.emailSender, deps.alerts))
	provSvc.SetRetryEscalator(retryEscalator)
	stopRollbackRetry := startRollbackRetrySweeper(cfg, sqlStore, provSvc)
	defer stopRollbackRetry()
	stopIdlePause := startIdlePauseScheduler(cfg, sqlStore, store, provSvc, pauseSvc, deps.emailSender, retryEscalator)
	defer stopIdlePause()

	_, stopStorageReap := startStorageReaper(cfg, sqlStore, deps.storageSvc)
	defer stopStorageReap()

	wireInPlaceRestore(deps.backupHandler.Service(), provSvc, store, vc, projectDB, deps.schemaHandler)
	stopMajorUpgradeRecovery := wireMajorUpgrades(cfg, sqlStore, majorUpgradeDeps{
		store: store, provSvc: provSvc, backupSvc: deps.backupHandler.Service(), kube: k8sClient, vault: vc,
		observers: []service.StatusObserver{projectDB, deps.schemaHandler},
	}, deps)
	defer stopMajorUpgradeRecovery()
	stopMaintenanceUpdates := startMaintenanceUpdates(cfg, sqlStore, store, provSvc, k8sClient, deps.emailSender)
	defer stopMaintenanceUpdates()
	if sqlStore != nil {
		stopRestoreSweeper := wireRestoreOrchestrator(cfg, sqlStore, store, deps, provSvc)
		defer stopRestoreSweeper()
	}

	defer startRateLimitCleanup(sqlStore, deps.rateTable)()
	stopCredits := startCreditsSweeper(cfg, sqlStore, deps.credits)
	defer stopCredits()
	defer startCreditMeter(cfg, sqlStore, deps.credits)()
	defer startCreditZero(cfg, sqlStore, deps, pauseSvc)()
	defer startCreditNotice(cfg, sqlStore, deps.emailSender)()
	stopAppRollouts := startAppRolloutSweeper(cfg, sqlStore, deps.appDeploySvc)
	defer stopAppRollouts()
	wireEgressCap(cfg, sqlStore, deps.appDeploySvc, deps.emailSender)
	defer startFreeLimitSweeper(cfg, sqlStore, deps.appDeploySvc, deps.fnHandler)()
	stopImageWatcher := startImageWatcher(cfg, deps.features, sqlStore, deps.appDeploySvc)
	defer stopImageWatcher()
	stopCrashGuard := startCrashGuard(cfg, sqlStore, store, k8sClient, deps)
	defer stopCrashGuard()
	defer startCodeLoadReconcile(cfg, sqlStore, deps)()
	stopRegistrySweep := startRegistrySweeper(leaderLock(sqlStore, appRegistrySweepLockID), deps.appRegistry)
	defer stopRegistrySweep()
	stopCredentialRenewal := startBackupCredentialRenewer(cfg, sqlStore, store, k8sClient, provSvc, deps.alerts, deps.emailSender)
	defer stopCredentialRenewal()
	stopRoleReconcile := startPlatformRoleReconcile(cfg, sqlStore, provSvc)
	defer stopRoleReconcile()
	stopRoleCertRenewal := startRoleCertificateRenewer(cfg, sqlStore, store, k8sClient, vc, provSvc, alertRoute{alerts: deps.alerts, mail: deps.emailSender})
	defer stopRoleCertRenewal()
	stopCopiesReconcile := startCopiesReconciler(cfg, sqlStore, store, k8sClient, provSvc)
	defer stopCopiesReconcile()
	stopMySQLTLS := startMySQLTLSMaintenance(cfg, sqlStore, vc, provSvc)
	defer stopMySQLTLS()
	stopGatewayWatch := startDocumentDBGatewayWatch(cfg, sqlStore, provSvc)
	defer stopGatewayWatch()
	stopDocumentRecordSync := startDocumentRecordSync(cfg, sqlStore, provSvc)
	defer stopDocumentRecordSync()
	stopDomainSweep := startAppDomainSweeper(cfg, sqlStore, deps.appDomainSvc)
	defer stopDomainSweep()

	stopSiteBuilds := startSiteBuildDispatcher(deps.siteBuilds)
	defer stopSiteBuilds()

	wiringDeps := featureWiringDeps(fnHandler, projectDB, pauseSvc)
	wiringDeps.DueWorkStore = dueWorkStoreOf(sqlStore) != nil
	wiringDeps.SitesAvailable, wiringDeps.SiteBuildRunner = cfg.SitesAvailable(), deps.siteBuilds.wired
	checkFeatureWiring(cfg, wiringDeps)

	r := buildRouter(cfg, sqlStore, store, deps)

	startServer(cfg, r, deps.ready, deps.streams, deps.appDeploySvc)
}

// featureWiringDeps reports what main actually built. The project database
// counts only when the function handler itself can open one, since schema
// apply and cron sync go through the handler, not through main's opener.
func featureWiringDeps(fnHandler *handler.FunctionHandler, projectDB *projectdb.Opener, pauseSvc *service.PauseService) wiring.Deps {
	return wiring.Deps{
		SchedulerInvoker:  fnHandler != nil && fnHandler.SchedulerInvoker() != nil,
		SchedulerProjects: projectDB != nil,
		ProjectDB:         projectDB != nil && fnHandler != nil && fnHandler.HasProjectDB(),
		// the cron half always has a claim: the platform advisory lock.
		CronLeader:      true,
		PauseService:    pauseSvc != nil,
		FunctionRuntime: fnHandler != nil,
	}
}

// checkFeatureWiring stops the process when a switched-on feature is
// missing a dependency it cannot work without. Run once, after everything
// is built and before anything is served, so a half-wired deployment fails
// at startup instead of answering requests that quietly do nothing.
func checkFeatureWiring(cfg config.AppConfig, deps wiring.Deps) {
	if err := wiring.Check(wiring.Features(cfg, deps)); err != nil {
		log.Fatal(err)
	}
}

// wireInPlaceRestore lets a project's database be replaced from its own
// backups (EXC-568). It holds the same lifecycle lease as pause and deletion,
// and the pools holding connections to the replaced database are told.
func wireInPlaceRestore(backupSvc *service.BackupService, provSvc *service.ProvisioningService,
	store storage.InstanceStore, vc vaultclient.VaultClient, observers ...service.StatusObserver) {
	backupSvc.SetInPlaceRestore(service.NewInPlaceRestore(service.InPlaceRestoreConfig{
		Projects:  provSvc,
		Instances: store,
		Probe:     service.NewVaultDatabaseProbe(vc).WithInstances(store),
		Observers: observers,
	}))
}

// wireRestoreOrchestrator builds the restore orchestrator, registers its
// single restore step, sweeps abandoned jobs, starts the periodic sweeper,
// and wires it into the backup handler. Extracted from runServer to keep
// that function's branching shallow. Returns the sweeper's stop.
func wireRestoreOrchestrator(cfg config.AppConfig, sqlStore storage.PlatformStore, store storage.InstanceStore, deps *handlerDeps, slots service.RestoreSlotSource) func() {
	orchestrator := service.NewRestoreOrchestrator(service.RestoreOrchestratorConfig{
		Jobs: sqlStore.RestoreJobs(),
		// A swept job's target project is told its restore was interrupted,
		// so the user reading the project sees why it is stuck.
		Instances: store,
		// A copy takes its organisation's slot when it is submitted.
		Slots: slots,
	})
	orchestrator.SetOrgGuard(newOrgGuard(store, sqlStore))
	backupSvc := deps.backupHandler.Service()
	backupSvc.SetOrgGuard(newOrgGuard(store, sqlStore))
	// Wrap the existing synchronous adapter.Restore as a single
	// orchestrator step. K8s mode keeps its CNPG flow untouched
	// (BackupService dispatches to K8sBackupAdapter); Docker mode
	// returns the same RESTORING placeholder Phase 1B ships with.
	// When the WAL-G fetch / restore-runner lands we replace this
	// step with a multi-stage pipeline — RestoreOrchestrator's
	// step list is the only thing that needs to change.
	orchestrator.SetSteps([]service.RestoreStep{
		{
			// The step's name is what a client polling the job reads.
			Name: domain.RestoreStepRestoring,
			Run: func(ctx context.Context, j *domain.RestoreJob) error {
				return runRestoreStep(ctx, store, backupSvc, j)
			},
		},
	})
	if err := orchestrator.SweepStale(context.Background()); err != nil {
		log.Printf("WARN: restore boot sweep: %v", err)
	}
	deps.backupHandler.SetRestoreOrchestrator(orchestrator)
	// Failing a job whose replica crashed must not wait for the next
	// restart, and only one replica should be doing it.
	lock := leaderLock(sqlStore, restoreSweepLockID)
	return orchestrator.StartSweeper(context.Background(), service.NewLeadership(lock), restoreSweepInterval)
}

// buildBackupCredentialIssuer mints Kubernetes projects' temporary backup
// credentials from the backup key (EXC-476). No provider leaves it nil: the
// feature check then refuses a Kubernetes boot that has a backup key, and a
// Docker platform keeps its key in this process.
func buildBackupCredentialIssuer(cfg config.AppConfig) *service.BackupCredentialIssuer {
	if cfg.BackupCredentialsProvider == "" {
		return nil
	}
	minter, err := objectcreds.NewMinter(cfg.BackupCredentialsProvider)
	if err != nil {
		log.Fatalf("BACKUP_CREDENTIALS_PROVIDER: %v", err)
	}
	if err := objectcreds.ValidateLifetimes(cfg.BackupCredentialsProvider, cfg.BackupCredentialsTTL, cfg.BackupCredentialsRenewInterval); err != nil {
		log.Fatalf("BACKUP_CREDENTIALS_TTL / BACKUP_CREDENTIALS_RENEW_INTERVAL: %v", err)
	}
	// R2 signing needs no network, so a store it cannot sign for is caught here
	// rather than on the first project.
	if cfg.BackupCredentialsProvider == objectcreds.ProviderR2 && cfg.BackupEndpoint != "" {
		if _, err := minter.Mint(context.Background(), objectcreds.Parent{
			AccessKeyID: cfg.BackupAccessKeyID, SecretAccessKey: cfg.BackupSecretAccessKey,
			Endpoint: cfg.BackupEndpoint, Bucket: cfg.BackupBucket,
		}, objectcreds.Scope{Prefix: "boot-check/", Access: objectcreds.ReadOnly, TTL: time.Minute}); err != nil {
			log.Fatalf("BACKUP_CREDENTIALS_PROVIDER=r2 cannot sign for the backup store: %v", err)
		}
	}
	issuer, err := service.NewBackupCredentialIssuer(service.BackupCredentialIssuerConfig{
		Minter:    minter,
		OpenStore: service.AWSObjectDeleterFactory(backupUsePathStyle()),
		TTL:       cfg.BackupCredentialsTTL,
		// A restore reads its source while the recovered cluster comes up.
		SourceTTL: cfg.RestoreReadyTimeout + time.Hour,
	})
	if err != nil {
		log.Fatalf("backup credentials: %v", err)
	}
	return issuer
}

// startBackupCredentialRenewer keeps every archiving project's temporary
// credential ahead of its expiry; one replica renews at a time.
func startBackupCredentialRenewer(cfg config.AppConfig, sqlStore storage.PlatformStore, store storage.InstanceStore, k8sClient k8s.KubeClient, provSvc *service.ProvisioningService, alerts *service.AlertingService, mail email.Sender) func() {
	issuer := provSvc.BackupCredentials()
	if issuer == nil || k8sClient == nil || cfg.ProvisionerMode == "docker" {
		return func() {
			// no Kubernetes project holds a temporary credential to renew
		}
	}
	lock := leaderLock(sqlStore, backupCredentialRenewLockID)
	renewer := service.NewBackupCredentialRenewer(service.BackupCredentialRenewerConfig{
		Instances: store, Kube: k8sClient, Storage: provSvc, Issuer: issuer,
	})
	wireRenewalAlerts(cfg, renewer, alerts, adminAlertNotifier(cfg, sqlStore, mail, alerts))
	log.Printf("Backup credential renewal started (every %s; credentials live %s, renewed at half-life)",
		cfg.BackupCredentialsRenewInterval, cfg.BackupCredentialsTTL)
	return renewer.Start(context.Background(), service.NewLeadership(lock), cfg.BackupCredentialsRenewInterval)
}

// alertRoute is where a renewer's platform alerts are raised and mailed.
type alertRoute struct {
	alerts *service.AlertingService
	mail   email.Sender
}

// startRoleCertificateRenewer keeps the platform roles' client certificates
// ahead of expiry (EXC-410); one replica renews at a time.
func startRoleCertificateRenewer(cfg config.AppConfig, sqlStore storage.PlatformStore, store storage.InstanceStore,
	k8sClient k8s.KubeClient, vc vaultclient.VaultClient, provSvc *service.ProvisioningService, route alertRoute) func() {
	if k8sClient == nil || vc == nil || cfg.ProvisionerMode == "docker" {
		return func() {
			// no Kubernetes project logs in with a client certificate
		}
	}
	lock := leaderLock(sqlStore, roleCertRenewLockID)
	renewer := service.NewRoleCertificateRenewer(service.RoleCertificateRenewerConfig{
		Instances: store, Kube: k8sClient, Vault: vc, RestartReplication: provSvc.RestartReplication,
		HoldProject: provSvc.HoldForWatcherRestart,
	})
	wireRoleCertAlerts(cfg, renewer, route.alerts, adminAlertNotifier(cfg, sqlStore, route.mail, route.alerts))
	log.Printf("Role certificate renewal started (every %s)", roleCertRenewInterval)
	return renewer.Start(context.Background(), service.NewLeadership(lock), roleCertRenewInterval)
}

// startPlatformRoleReconcile re-runs the registration SQL on running projects
// registered before EXC-623, so they lose the app role's write access to the
// excalibase schema; one replica runs it, at start and then on a timer.
func startPlatformRoleReconcile(cfg config.AppConfig, sqlStore storage.PlatformStore, provSvc *service.ProvisioningService) func() {
	lock := leaderLock(sqlStore, platformRoleReconcileLockID)
	return provSvc.StartRoleReconcile(context.Background(), service.NewLeadership(lock), platformRoleReconcileInterval)
}

const (
	// platformRoleReconcileLockID is the advisory lock the reconcile leads on.
	platformRoleReconcileLockID int64 = 0x7263_6f6e_6369_0623
	// platformRoleReconcileInterval is how soon a resumed or skipped project is reached.
	platformRoleReconcileInterval = 10 * time.Minute
)

// startCopiesReconciler raises a three-copy database's replication rule once
// every copy is ready and keeps the recorded copies true (EXC-952); one replica
// runs it, and it never lowers a rule.
func startCopiesReconciler(cfg config.AppConfig, sqlStore storage.PlatformStore, store storage.InstanceStore,
	k8sClient k8s.KubeClient, provSvc *service.ProvisioningService) func() {
	if k8sClient == nil || cfg.ProvisionerMode == "docker" {
		return func() {
			// a single host runs one copy, which has nothing to raise
		}
	}
	reconciler := service.NewCopiesReconciler(service.CopiesReconcilerConfig{Instances: store, Kube: k8sClient, CopiesOn: provSvc.PerDatabaseCopies, Claimer: provSvc})
	log.Printf("Copies reconcile started (every %s)", copiesReconcileInterval)
	return reconciler.Start(context.Background(), service.NewLeadership(leaderLock(sqlStore, copiesReconcileLockID)), copiesReconcileInterval)
}

const (
	copiesReconcileLockID   int64 = 0x6370_7972_6563_0952
	copiesReconcileInterval       = 2 * time.Minute
)

// logsRoute is where a project, a function and an app each serve their logs, which a read-only token may not read.
const logsRoute = "/logs"

const (
	roleCertRenewLockID   int64 = 0x7263_6572_7431_0410
	roleCertRenewInterval       = 6 * time.Hour
)

// startMySQLTLSMaintenance reloads renewed MySQL server certificates and
// refiles a changed server CA (EXC-589); one replica runs it at a time.
func startMySQLTLSMaintenance(cfg config.AppConfig, sqlStore storage.PlatformStore, vc vaultclient.VaultClient,
	provSvc *service.ProvisioningService) func() {
	if vc == nil {
		return func() {
			// no vault records to keep current
		}
	}
	lock := leaderLock(sqlStore, mysqlTLSLockID)
	log.Printf("MySQL TLS maintenance started (every %s)", mysqlTLSInterval)
	return service.NewMySQLTLSMaintenance(provSvc).Start(context.Background(), service.NewLeadership(lock), mysqlTLSInterval)
}

// cert-manager renews 30 days ahead, so a 6-hour pass leaves ample margin.
const (
	mysqlTLSLockID   int64 = 0x6d79_746c_7335_0589
	mysqlTLSInterval       = 6 * time.Hour
)

// backupCredentialRenewLockID is the advisory lock the renewer leads on.
const backupCredentialRenewLockID int64 = 0x0b4c_2e76_e476_91d3

// startAppRolloutSweeper ends deploys whose rollout watch died with the
// replica running it; a no-op when app hosting is off.
func startAppRolloutSweeper(cfg config.AppConfig, sqlStore storage.PlatformStore, deploys *service.AppDeployService) func() {
	if !cfg.AppHostingEnabled || deploys == nil {
		return func() {
			// app hosting is off: no deploys to resume
		}
	}
	lock := leaderLock(sqlStore, appRolloutSweepLockID)
	return deploys.StartRolloutSweeper(context.Background(), service.NewLeadership(lock), appRolloutSweepInterval)
}

const (
	appRolloutSweepLockID   int64 = 0x6168_0acb_3a9d_52e1
	appRolloutSweepInterval       = time.Minute
)

// The image watcher asks each opted-in app's registry at most every five
// minutes plus jitter; its loop wakes every 30s to start the checks that are due.
const (
	appImageWatchLockID   int64 = 0x6168_0acb_1a6e_57c4
	appImageWatchInterval       = 5 * time.Minute
	appImageWatchTick           = 30 * time.Second
)

// imageWatcherWanted: auto-deploy is part of the pipeline, dark until it is on (EXC-554).
func imageWatcherWanted(ctx context.Context, cfg config.AppConfig, flags features.Flags) bool {
	return cfg.AppHostingEnabled && features.Enabled(ctx, flags, features.Pipeline)
}

// startImageWatcher runs auto-deploy (EXC-542) on the leading replica.
func startImageWatcher(cfg config.AppConfig, flags features.Flags, sqlStore storage.PlatformStore, deploys *service.AppDeployService) func() {
	if !imageWatcherWanted(context.Background(), cfg, flags) || sqlStore == nil || deploys == nil {
		return func() {
			// no app hosting, pipeline dark or no platform store: nothing to watch
		}
	}
	lock := leaderLock(sqlStore, appImageWatchLockID)
	watcher := service.NewImageWatcher(apphost.NewPostgresAppStore(sqlStore.DB()), deploys, appImageWatchInterval)
	return watcher.Start(context.Background(), service.NewLeadership(lock), appImageWatchTick)
}

// metricsTable is the platform DB's metrics and alert tables.
type metricsTable interface {
	service.MetricsHistory
	service.AlertStore
}

const (
	metricsSampleLockID   int64 = 0x6d65_7472_6963_7331
	metricsSampleInterval       = time.Minute
)

// wireMetricsHistory keeps alerts in the platform DB and, on Kubernetes or a
// single host with hostmetrics on, samples every running database, and with
// requestmetrics on every graphql and auth pod, into it once a minute on the
// leading replica. The returned stop ends the sampler; with no loop it does nothing.
func wireMetricsHistory(cfg config.AppConfig, sqlStore storage.PlatformStore, k8sClient k8s.KubeClient, metrics *service.MetricsService, alerts *service.AlertingService, requests *service.RequestMetricsService, mail email.Sender) (stop func()) {
	table, ok := sqlStore.(metricsTable)
	if !ok {
		if err := measurementBuiltError(netMeterOn(cfg), behaviourReviewOn(cfg), false, false, false); err != nil {
			log.Fatal(err)
		}
		return func() {
			// no sampler was started, so there is nothing to stop
		}
	}
	alerts.SetStore(table)
	sampler := requestSampling(cfg, requests)
	if !metricsLoopRuns(cfg, k8sClient, sampler) {
		return func() {
			// no sampler was started, so there is nothing to stop
		}
	}
	metrics.SetHistory(table, alerts)
	notifier := adminAlertNotifier(cfg, sqlStore, mail, alerts)
	var checks service.SamplerGroup
	if source, ok := k8sClient.(service.PodPressureSource); ok {
		monitor := service.NewPodPressureMonitor(source, alerts, time.Now)
		if notifier != nil {
			monitor.SetNotifier(notifier)
		}
		checks = append(checks, monitor)
	}
	if archive := walArchiveSampler(cfg, k8sClient, sqlStore, alerts, notifier); archive != nil {
		checks = append(checks, archive)
	}
	meter := netMeterSampler(cfg, sqlStore, k8sClient)
	if meter != nil {
		checks = append(checks, meter)
	}
	detector := behaviourSampler(cfg, sqlStore, behaviourBlindAlert(alerts, notifier))
	if detector != nil {
		checks = append(checks, detector)
	}
	if err := measurementBuiltError(netMeterOn(cfg), behaviourReviewOn(cfg), meter != nil, detector != nil, true); err != nil {
		log.Fatal(err)
	}
	if len(checks) > 0 {
		metrics.SetClusterSampler(checks)
	}
	if sampler != nil {
		metrics.SetRequestSampler(sampler)
	}
	stopWatchdog := startBehaviourWatchdog(cfg, sqlStore, behaviourBlindAlert(alerts, notifier))
	lock := leaderLock(sqlStore, metricsSampleLockID)
	stopSampler := metrics.StartSampler(context.Background(), service.NewLeadership(lock), metricsSampleInterval)
	return func() {
		stopWatchdog()
		stopSampler()
	}
}

// metricsLoopRuns is Kubernetes, or a single host with host monitoring or
// request charts on (EXC-673): request charts must not need host monitoring.
func metricsLoopRuns(cfg config.AppConfig, k8sClient k8s.KubeClient, requests service.RequestSampler) bool {
	if k8sClient != nil && cfg.ProvisionerMode != "docker" {
		return true
	}
	return hostMonitoringOn(cfg) || netMeterOn(cfg) || behaviourReviewOn(cfg) || (cfg.ProvisionerMode == "docker" && requests != nil)
}

// newRequestMetricsService reads the request_metrics table and scrapes the
// configured targets, every pod behind each name (EXC-656).
func newRequestMetricsService(cfg config.AppConfig, sqlStore storage.PlatformStore, instances storage.InstanceStore) *service.RequestMetricsService {
	table, ok := sqlStore.(service.RequestMetricsStore)
	if !ok {
		return nil
	}
	return service.NewRequestMetricsService(requestmetrics.NewScraper(cfg.RequestMetricsTargets, net.DefaultResolver), table, instances)
}

// requestSampling is the request sample the metrics loop takes: none while
// the requestmetrics feature is off or no target is configured.
func requestSampling(cfg config.AppConfig, requests *service.RequestMetricsService) service.RequestSampler {
	if requests == nil || !features.Enabled(context.Background(), cfg.Features(), features.RequestMetrics) {
		return nil
	}
	if len(cfg.RequestMetricsTargets) == 0 {
		log.Printf("request metrics: the feature is on but REQUEST_METRICS_TARGETS is empty; nothing is scraped")
		return nil
	}
	return requests
}

// metricsEndpointTotals is the running totals table, kept only while the
// metrics endpoint is on so turning it off writes nothing new (EXC-657).
func metricsEndpointTotals(cfg config.AppConfig, sqlStore any) service.RequestTotalsStore {
	if !features.Enabled(context.Background(), cfg.Features(), features.MetricsEndpoint) {
		return nil
	}
	totals, _ := sqlStore.(service.RequestTotalsStore)
	return totals
}

func newMetricsKeysHandler(sqlStore storage.PlatformStore) *handler.MetricsKeysHandler {
	keys, ok := sqlStore.(handler.MetricsKeyStore)
	if !ok {
		return nil
	}
	audit, _ := sqlStore.(interface {
		LogAudit(ctx context.Context, entry *domain.AuditEntry) error
	})
	return handler.NewMetricsKeysHandler(keys, audit)
}

func newMetricsEndpointHandler(sqlStore storage.PlatformStore, totals service.RequestTotalsStore) *handler.MetricsEndpointHandler {
	history, ok := sqlStore.(service.MetricsHistory)
	if !ok {
		return nil
	}
	return handler.NewMetricsEndpointHandler(service.NewMetricsExportService(history, totals))
}

// newLogDrainService serves log forwarding (EXC-658); nil without the
// platform DB tables. It runs no loop: the forwarder pod pulls.
func newLogDrainService(cfg config.AppConfig, sqlStore any, vc vaultclient.VaultClient, provSvc *service.ProvisioningService) *service.LogDrainService {
	drains, ok := sqlStore.(service.LogDrainStore)
	if !ok {
		return nil
	}
	var logs service.ProjectLogReader
	lokiURL, singleHost := drainLogStore(cfg)
	if lokiURL != "" {
		logs = service.NewLokiReader(lokiURL, &http.Client{})
	}
	instances := func(projectID string) (*domain.DatabaseInstance, error) {
		inst, err := provSvc.GetInstance(projectID)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", service.ErrProjectNotFound, err)
		}
		return inst, nil
	}
	return service.NewLogDrainService(service.LogDrainDeps{Store: drains, Vault: vc, Instances: instances, Logs: logs, SingleHost: singleHost})
}

// drainLogStore is the Loki drains read: on a single host the one hostlogs
// fills (EXC-672), with its shipper's labels; otherwise the chart's.
func drainLogStore(cfg config.AppConfig) (string, bool) {
	if cfg.ProvisionerMode != "docker" {
		return cfg.LokiURL, false
	}
	if !features.Enabled(context.Background(), cfg.Features(), features.HostLogs) || cfg.HostLogs.LokiURL == "" {
		return "", false
	}
	return cfg.HostLogs.LokiURL, true
}

// newBackupHandler records started database copies in the audit log (EXC-667).
func newBackupHandler(backupSvc *service.BackupService, sqlStore any) *handler.BackupHandler {
	backups := handler.NewBackupHandler(backupSvc)
	if audit, ok := sqlStore.(interface {
		LogAudit(ctx context.Context, entry *domain.AuditEntry) error
	}); ok {
		backups.SetAudit(audit)
	}
	return backups
}

func newLogDrainsHandler(drains *service.LogDrainService, sqlStore any) *handler.LogDrainsHandler {
	if drains == nil {
		return nil
	}
	audit, _ := sqlStore.(interface {
		LogAudit(ctx context.Context, entry *domain.AuditEntry) error
	})
	return handler.NewLogDrainsHandler(drains, audit)
}

// allowListRoutes mounts the allow-list even before its service is wired,
// answering 503 until it is.
func (d *handlerDeps) allowListRoutes() func(chi.Router) {
	if d.dbAllowListHandler == nil {
		return handler.NewDBAllowListHandler(nil, nil).Routes
	}
	return d.dbAllowListHandler.Routes
}

// newDBAllowListHandler starts without its service, which is wired once built.
func newDBAllowListHandler(sqlStore any) *handler.DBAllowListHandler {
	audit, _ := sqlStore.(interface {
		LogAudit(ctx context.Context, entry *domain.AuditEntry) error
	})
	return handler.NewDBAllowListHandler(nil, audit)
}

func newLogForwarderHandler(drains *service.LogDrainService, token string) *handler.LogForwarderHandler {
	if drains == nil {
		return nil
	}
	return handler.NewLogForwarderHandler(drains, token)
}

// restoreSweepLockID is the advisory lock the restore sweeper leads on. It
// must stay distinct from every other advisory lock id the platform takes.
const restoreSweepLockID int64 = 0x51c2_7d0e_9a41_3b77

// restoreSweepInterval is how often the leader looks for restores whose
// driver has gone silent. Two sweeps inside the staleness bound is enough:
// the bound, not this, decides how long a job may go unheard.
const restoreSweepInterval = 30 * time.Second

// runRestoreStep resolves the source instance and dispatches the restore to
// the backup service with the request the job was started with.
func runRestoreStep(ctx context.Context, store storage.InstanceStore, backupSvc *service.BackupService, j *domain.RestoreJob) error {
	inst, err := store.FindByProjectID(j.SourceProjectID)
	if err != nil || inst == nil {
		return fmt.Errorf("source project %s not found", j.SourceProjectID)
	}
	req, err := restoreStepRequest(j)
	if err != nil {
		return err
	}
	if req.InPlace() {
		return backupSvc.RestoreInPlace(ctx, j.SourceProjectID, req)
	}
	return backupSvc.RestoreSubmittedCopy(ctx, j.SourceProjectID, req)
}

// restoreStepRequest is the request the job was started with, for the project
// the job names. Nothing is rebuilt from the job row.
func restoreStepRequest(j *domain.RestoreJob) (domain.RestoreRequest, error) {
	if j.Request.TargetProjectID == "" || j.Request.TargetProjectID != j.NewProjectID {
		return domain.RestoreRequest{}, fmt.Errorf("restore job %s carries no request for project %s", j.ID, j.NewProjectID)
	}
	return j.Request, nil
}

// Advisory-lock keys, one per scheduled sweep. Each is FNV-1a of the
// scheduler's name, and they must stay distinct: two sweeps sharing a key
// would mean whichever replica claimed it first silently stops the other from
// ever running. Positive so the value survives any signed/unsigned handling
// on the way to pg_try_advisory_lock.
const (
	backupSchedulerLockID int64 = 0x6168_0acb_4233_4b21
	idlePauseLockID       int64 = 0x6168_0acb_1d1e_9a05
	storageReapLockID     int64 = 0x6168_0acb_7c41_35d3
)

// wireBackupScheduler hands the scheduler, when there is one, to the backup
// handler and to the projects that run a schedule from create.
func wireBackupScheduler(backupHandler *handler.BackupHandler, provSvc *service.ProvisioningService, scheduler *service.BackupScheduler) {
	if scheduler == nil {
		return
	}
	backupHandler.SetScheduler(scheduler)
	// A single host's Postgres projects run their plan's schedule from create (EXC-593).
	provSvc.SetBackupSchedules(scheduler)
}

// startBackupScheduler launches the cron runtime and replays the
// persistent schedule. Returns the scheduler (so the handler can be
// wired post-construction) and a stop function for graceful shutdown.
// In single-process self-hosted deployments the leader lock is a
// no-op; cloud uses a Postgres advisory lock so multi-replica
// platforms only fire once per tick.
func startBackupScheduler(cfg config.AppConfig, sqlStore storage.PlatformStore, backupHandler *handler.BackupHandler) (*service.BackupScheduler, func()) {
	if backupHandler == nil || sqlStore == nil {
		return nil, func() {
			// no-op stop: scheduler was never started, nothing to release.
		}
	}
	lock := leaderLock(sqlStore, backupSchedulerLockID)
	scheduler := service.NewBackupScheduler(service.BackupSchedulerConfig{
		Schedules:   sqlStore.BackupSchedules(),
		Backups:     backupHandler.Service(),
		Lock:        lock,
		Due:         dueWorkStoreOf(sqlStore),
		DueRequired: !legacyBackupCronRuns(cfg),
	})
	if !legacyBackupCronRuns(cfg) {
		// The dispatcher fires backups; the scheduler only records schedules.
		return scheduler, scheduler.Stop
	}
	if err := scheduler.Start(context.Background()); err != nil {
		log.Printf("WARN: backup scheduler start: %v", err)
		return nil, func() {
			// no-op stop: scheduler failed to start, nothing to release.
		}
	}
	return scheduler, scheduler.Stop
}

// startIdlePauseScheduler boots the EXC-280 sweep: every hour, ACTIVE projects
// on tiers with autoPauseAfterDays = N > 0 are warned after N-1 idle days and
// paused (pre-pause backup included, via PauseService) after N. Cloud replicas
// elect a leader through a Postgres advisory lock so only one sweeps per tick.
// Gated by EXCALIBASE_AUTOPAUSE_ENABLED (default: on in cloud, off self-hosted).
func startIdlePauseScheduler(
	cfg config.AppConfig,
	sqlStore storage.PlatformStore,
	store storage.InstanceStore,
	provSvc *service.ProvisioningService,
	pauseSvc *service.PauseService,
	sender email.Sender,
	escalator *service.RetryEscalator,
) func() {
	noop := func() {
		// nothing started, nothing to stop
	}
	run, judgesIdle := idleSweepModes(cfg, cfg.Features())
	if !run {
		log.Println("Idle auto-pause disabled (EXCALIBASE_AUTOPAUSE_ENABLED)")
		return noop
	}
	if pauseSvc == nil || (judgesIdle && sqlStore == nil) {
		log.Println("WARN: idle auto-pause enabled but no pause service is wired — sweep not started")
		return noop
	}
	lock := leaderLock(sqlStore, idlePauseLockID)
	scheduler := service.NewIdlePauseScheduler(service.IdlePauseSchedulerConfig{
		Instances: store,
		Activity:  sqlStore,
		Tiers:     provSvc.TierConfig,
		Pauser:    pauseSvc,
		// A project left in RESUMING has its database up and no CDC, and
		// nothing else would ever notice (EXC-403).
		Resumer:  pauseSvc,
		Audit:    sqlStore,
		Lock:     lock,
		Interval: cfg.AutoPauseInterval,
		// A pause or resume still running is not retried underneath itself (EXC-590).
		StuckRetryAfter: cfg.StuckRetryAfter,
		// Self-heal reaches every plan and runs with auto-pause off (EXC-873).
		SelfHeal:     selfHealOn(cfg, cfg.Features()),
		IdleDisabled: !judgesIdle,
		Escalator:    escalator,
		Notifier: service.NewIdleWarnEmail(service.IdleWarnEmailConfig{
			Users:        sqlStore,
			Sender:       sender,
			ProductName:  cfg.EmailProductName,
			DashboardURL: studioURL(cfg),
		}),
	})
	if reader := mysqlIdleActivity(cfg, provSvc.MySQLWorkReader()); reader != nil {
		scheduler.SetEngineActivity(domain.MySQL, reader, sqlStore)
	}
	scheduler.Start(context.Background())
	log.Printf("Idle auto-pause sweep started (every %s; warning at N-1 days, pause at N per tier)", cfg.AutoPauseInterval)
	return scheduler.Stop
}

// storageReapGrace is how long an object with no catalogue row is left alone
// before the sweep treats it as an abandoned upload. It must outlast a signed
// URL plus the round trip a client needs to confirm; STORAGE_REAP_GRACE (a Go
// duration, e.g. "6h") raises it for operators whose clients take longer. An
// unparseable value is fatal rather than silently replaced — an operator who
// set it meant it.
func storageReapGrace() time.Duration {
	raw := os.Getenv("STORAGE_REAP_GRACE")
	if raw == "" {
		return storagesvc.DefaultUnconfirmedGrace
	}
	grace, err := time.ParseDuration(raw)
	if err != nil || grace <= 0 {
		log.Fatalf("STORAGE_REAP_GRACE must be a positive Go duration, got %q", raw)
	}
	return grace
}

// startStorageReaper boots the sweep that deletes objects which reached the
// blob plane but were never confirmed. They carry no catalogue row, so quota
// accounting cannot see them and no other path can even name them: without
// this sweep a caller could take an upload URL, PUT to it, never confirm, and
// repeat, without ever meeting a limit.
//
// Returns nil when storage is not configured — there is no blob plane to
// sweep, so the sweep does not exist rather than running and failing. Cloud
// replicas elect a leader on their own advisory key so only one sweeps.
func startStorageReaper(cfg config.AppConfig, sqlStore storage.PlatformStore, storageSvc *storagesvc.Service) (*service.StorageReaper, func()) {
	noop := func() {
		// nothing started, nothing to stop
	}
	if storageSvc == nil {
		return nil, noop
	}
	lock := leaderLock(sqlStore, storageReapLockID)
	grace := storageReapGrace()
	reaper := service.NewStorageReaper(service.StorageReaperConfig{
		Storage: storageSvc,
		Lock:    lock,
		Grace:   grace,
	})
	reaper.Start(context.Background())
	log.Printf("Storage reaper started (every %s; unconfirmed uploads collected after %s)",
		service.DefaultStorageReapInterval, grace)
	return reaper, reaper.Stop
}

// studioURL is the first concrete CORS origin — the Studio the operator
// serves — used as the dashboard link in owner-facing emails. Empty when the
// allowlist is a wildcard.
func studioURL(cfg config.AppConfig) string {
	for _, origin := range cfg.CORSOrigins {
		if strings.HasPrefix(origin, "http") {
			return origin
		}
	}
	return ""
}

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
	return scheduler.Limits{
		Batch:              cfg.SchedulerBatch,
		ProjectConcurrency: cfg.SchedulerProjectConcurrency,
		GlobalConcurrency:  cfg.SchedulerGlobalConcurrency,
		MaxArgsBytes:       cfg.SchedulerMaxArgsBytes,
		MaxAttempts:        cfg.SchedulerMaxAttempts,
		CronMinInterval:    cfg.CronMinInterval,
		CronMaxJobs:        cfg.CronMaxJobsPerProject,
		ProjectTimeout:     cfg.SchedulerProjectTimeout,
		ClaimLease:         cfg.SchedulerClaimLease,
	}
}

// handlerDeps groups all wired handlers + middleware used during route mounting.
// Centralising the bag keeps buildRouter focused on routing rather than wiring.
type handlerDeps struct {
	// stopMetricsHistory ends the metrics sampler and the behaviour watchdog at shutdown.
	stopMetricsHistory func()
	// ready answers /readyz: draining, the platform database and the vault. Nil answers not ready.
	ready *readiness.Checker
	// streams ends event streams and upgraded requests as shutdown begins; nil never does.
	streams *streamGate
	// orgGuard refuses writes on a suspended owner's projects at the project gate (EXC-845); nil allows all.
	orgGuard *orgguard.Guard
	// containerFinder and containerProjects are the project container API's store
	// and handler (EXC-764 P4); nil leaves it unmounted.
	containerFinder storage.ContainerFinder
	// containerReplicas says whether a project holds a read replica, so no workload is put into it (EXC-956).
	containerReplicas storage.ContainerReplicaChecker
	containerProjects *handler.ContainerProjectHandler
	// trustGate refuses container writes on a limited owner's projects (EXC-899); nil allows all.
	trustGate   *trust.Gate
	suspensions *adminconsole.SuspensionService
	provHandler *handler.ProvisioningHandler
	// replicaHandler lists and creates read replicas (EXC-956), behind READREPLICAS.
	replicaHandler    *handler.ReplicaHandler
	sdkKeysHandler    *handler.SDKKeysHandler
	aiActivityHandler *handler.AIActivityHandler
	endUsersHandler   *handler.EndUsersHandler
	metricsHandler    *handler.MetricsHandler
	backupHandler     *handler.BackupHandler
	perfHandler       *handler.PerformanceHandler
	queryStatsHandler *handler.QueryStatsHandler
	// requestMetricsHandler serves the request charts; nil without the platform DB table.
	requestMetricsHandler *handler.RequestMetricsHandler
	auditHandler          *handler.AuditHandler
	snapshotHandler       *handler.SnapshotHandler
	// trustedOrigins may use the session cookie on a GET that dumps a database.
	trustedOrigins     []string
	migrationHandler   *handler.MigrationHandler
	alertHandler       *handler.AlertHandler
	setupHandler       *handler.SetupHandler
	pgHandler          *handler.ParameterGroupHandler
	emailTokensHandler *handler.EmailTokensHandler
	internalEmail      *handler.InternalEmailHandler
	storageHandler     *handler.StorageHandler
	// s3KeysHandler issues S3 access keys (EXC-630); nil without storage and a vault.
	s3KeysHandler *handler.S3KeysHandler
	// documentsHandler is Studio's DocumentDB document browser; nil without
	// Kubernetes, which is where DocumentDB projects run.
	documentsHandler *handler.DocumentBrowserHandler
	adminHandler     *handler.AdminHandler
	// adminConsoleHandler is the platform admin's view of every account, org and project (EXC-757).
	adminConsoleHandler *handler.AdminConsoleHandler
	// adminAnalyticsHandler is the read-only numbers behind the console's analytics tabs (EXC-898).
	adminAnalyticsHandler *handler.AdminAnalyticsHandler
	// adminNetworkHandler is the Network tab's attack view (EXC-924).
	adminNetworkHandler *handler.AdminNetworkHandler
	// dbIsolationHandler is the admin's isolate / restore of a database under attack (EXC-921).
	dbIsolationHandler *handler.AdminDBIsolationHandler
	// adminAttentionHandler pages the lists of the console's needs-attention card (EXC-898).
	adminAttentionHandler *handler.AdminAttentionHandler
	// adminBehaviourHandler lists and dismisses behaviour reviews (EXC-844); nil when the store keeps none.
	adminBehaviourHandler *handler.AdminBehaviourHandler
	// adminSigningKeys rotates the platform token-signing key (EXC-17); nil when the vault cannot do compare-and-set writes.
	adminSigningKeys *handler.AdminSigningKeysHandler
	// tenantsAdminHandler lists and recreates tenant containers that hold NET_RAW (EXC-683); nil off a single host.
	tenantsAdminHandler *handler.AdminTenantContainersHandler
	// abuseTriageHandler serves the read-only triage agent (EXC-756); nil while behaviour review is off.
	abuseTriageHandler *abusetriage.Handler
	// adminAudit serves the console's audit log and account page (EXC-856); nil leaves the routes unmounted.
	adminAudit *handler.AdminAuditHandler
	// noticeHandler serves the Studio notice banner's read route (EXC-950); nil leaves it unmounted.
	noticeHandler *handler.NoticeHandler
	// adminAssertions checks Cloudflare Access assertions on the admin host; nil builds the real one from config.
	adminAssertions adminaccess.Checker
	// adminGateOverride replaces the gate built from config; tests that probe other layers use it.
	adminGateOverride *adminaccess.GateConfig
	authHandler       *handler.AuthHandler
	studioMFAHandler  *handler.StudioMFAHandler
	oauthHandler      *handler.StudioOAuthHandler
	// trustVerifyHandler is how a limited account verifies with GitHub (EXC-899); nil leaves the routes unmounted.
	trustVerifyHandler *handler.TrustVerifyHandler
	ssoHandler         *handler.SSOProvidersHandler
	svcAcctHandler     *handler.ServiceAccountHandler
	orgHandler         *handler.OrgHandler
	// creditsHandler serves credits (EXC-866); nil when the store keeps no ledger.
	creditsHandler *handler.CreditsHandler
	// planBudgetHandler shows an org its plan budget (EXC-901); nil when the store cannot report it.
	planBudgetHandler *handler.PlanBudgetHandler
	// retainedBackups lists the service backups held for an org's deleted projects (EXC-944); nil when the store keeps none.
	retainedBackups *handler.RetainedBackupsHandler
	// credits is the credit service the sweeper and the verification paths use.
	credits         *credits.Service
	vaultHandler    *handler.VaultHandler
	schemaHandler   *handler.SchemaHandler
	backfillHandler *handler.BackfillHandler
	realtimeHandler *handler.RealtimeHandler
	fnHandler       *handler.FunctionHandler
	// tableImportHandler loads CSV, XLSX and Google Sheets into a table (EXC-368).
	tableImportHandler *handler.TableImportHandler
	// permissionHandler serves permissions, tracked functions and function
	// permissions (EXC-370 step C).
	permissionHandler *handler.PermissionHandler
	// advisorsHandler serves a project's security and performance checks (EXC-655).
	advisorsHandler *handler.AdvisorsHandler
	appHandler      *handler.AppHandler
	// siteHandler serves Sites (EXC-353); it answers 503 where Cloudflare is not configured.
	siteHandler *handler.SiteHandler
	// siteDeployTokens resolves a site's CI deploy token (EXC-620) for the root gate.
	siteDeployTokens custommw.DeployTokenResolver
	// siteBuilds is git builds of sites (EXC-354): its routes and its dispatcher.
	siteBuilds       siteBuilds
	storageBudgetH   *handler.StorageBudgetHandler
	appDeploySvc     *service.AppDeployService
	appDeployHandler *handler.AppDeployHandler
	appSecretHandler *handler.AppSecretHandler
	// registryCredHandler stores a project's private-registry credentials, write-only.
	registryCredHandler *handler.RegistryCredentialHandler
	appLogHandler       *handler.AppLogHandler
	tierHandler         *handler.TierHandler
	pgCatalogHandler    *handler.PostgresCatalogHandler
	capDeps             *capacityDeps
	// rateTable holds the shared rate-limit windows; the leader sweeps the expired ones.
	rateTable *ratelimit.Postgres
	rlUnauth  func(http.Handler) http.Handler
	// rlStatus limits the anonymous status reads (setup and setup-status) in a bucket of their own, so polling them never spends the credential budget of rlUnauth.
	rlStatus func(http.Handler) http.Handler
	rlAuthed func(http.Handler) http.Handler
	// rlTrustVerify caps the trust card's calls per account; the wait between two checks is the real limit (EXC-899).
	rlTrustVerify func(http.Handler) http.Handler
	rlDataPlane   func(http.Handler) http.Handler
	// appDomainSvc and appDomainHandler are nil while custom domains are off.
	appDomainSvc     *service.AppDomainService
	appDomainHandler *handler.AppDomainHandler
	// appNetworkHandler turns the project's private network between apps on and off (EXC-524).
	appNetworkHandler *handler.AppNetworkHandler
	// appTemplateHandler lists and deploys the built-in templates (EXC-526).
	appTemplateHandler *handler.AppTemplateHandler
	// rlMailSend bounds the routes that make the platform send mail. It is far
	// tighter than rlAuthed because the cost of overuse is not our CPU, it is
	// the sending domain's reputation.
	rlMailSend func(http.Handler) http.Handler
	// rlTokenCreate bounds personal access token minting per user (EXC-536),
	// so a stolen session cannot mint credentials in bulk.
	rlTokenCreate func(http.Handler) http.Handler
	// keyFailureGuard bounds failed access-key attempts per network; nil throttles nothing.
	keyFailureGuard auth.FailureGuard
	// rlOrgCreate bounds organization creation per user (EXC-553).
	rlOrgCreate func(http.Handler) http.Handler
	// rlMetricsScrape bounds scrapes of a project's metrics endpoint (EXC-657).
	rlMetricsScrape func(http.Handler) http.Handler
	// metricsKeysHandler and metricsEndpointHandler serve the Prometheus
	// endpoint and its keys (EXC-657); nil without the platform DB tables.
	metricsKeysHandler     *handler.MetricsKeysHandler
	metricsEndpointHandler *handler.MetricsEndpointHandler
	// hostMonitoringHandler serves a single host's monitoring (EXC-670); nil while hostmetrics is off.
	hostMonitoringHandler *handler.HostMonitoringHandler
	// logDrainsHandler and logForwarderHandler serve log forwarding
	// (EXC-658); nil without the platform DB tables.
	logDrainsHandler *handler.LogDrainsHandler
	// majorUpgradeHandler serves major version upgrades (EXC-668); nil
	// without a platform store to record runs in.
	majorUpgradeHandler *handler.MajorUpgradeHandler
	logForwarderHandler *handler.LogForwarderHandler
	// dbReadAddressHandler serves a database's read-only address (EXC-666).
	dbReadAddressHandler *handler.DBReadAddressHandler
	// registryToken is the internal registry's token service (EXC-540); nil without one.
	registryToken http.Handler
	// internalRegistryH rotates a project's internal-registry pull credential (EXC-540).
	internalRegistryH *handler.InternalRegistryHandler
	// internalRegistry is the platform's registry for git builds; nil without one.
	internalRegistry *appregistry.Internal
	// appRegistry is the issuing registry's client and sweeper, shared by the sweep and app builds.
	appRegistry appRegistryParts
	// mcpAudit records every tool call made through /mcp (EXC-544).
	mcpAudit mcpserver.AuditLogger
	// mcpConfirms keeps the destructive tools' confirmation tokens in the platform database, so
	// every replica redeems what another minted (EXC-914); nil keeps them in process.
	mcpConfirms storage.MCPConfirmStore
	// features decides what ships dark (EXC-554); routes ask it per request.
	features features.Flags
	// activity marks a project as seen on every successful project-scoped
	// call (EXC-279). Mounted after the access guards so rejected calls never
	// count.
	activity func(http.Handler) http.Handler
	// emailSender is shared with post-construction wiring (idle-pause warnings).
	emailSender email.Sender
	// alerts is the platform alert table the renewal and archive checks raise into.
	alerts *service.AlertingService
	// storageSvc is nil when R2 is not configured; the reaper is started
	// from it after the handlers are built.
	storageSvc *storagesvc.Service

	// dbAllowListHandler serves the public port's allow-list (EXC-665).
	dbAllowListHandler *handler.DBAllowListHandler
	// dbBansHandler serves the public port's blocked addresses (EXC-923).
	dbBansHandler *handler.DBBansHandler
}

// newPermissionHandler serves API permissions; tracking a function reads its
// live definition from the project database.
func newPermissionHandler(cfg config.AppConfig, sqlStore storage.PlatformStore, projects handler.ProjectFinder,
	projectDB permissions.ProjectPools) *handler.PermissionHandler {
	live := permissions.NewProjectDatabase(projectDB,
		schema.NewIntrospector().WithStatementTimeout(cfg.ProjectDBStatementTimeout))
	return handler.NewPermissionHandler(sqlStore.Permissions(), projects, live)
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
	fnHandler.SetOrgGuard(newOrgGuard(store, sqlStore))
	fnHandler.SetContainerGate(newTrustGate(cfg, store, sqlStore))
	wireFunctionFreeLimits(cfg, fnHandler, store, sqlStore, egressCapsOf(cfg, sqlStore))
	if pg, ok := sqlStore.(*pgstore.Store); ok {
		fnHandler.SetRuntimeBudget(pg)
		recordFunctionRuntimes(cfg, pg, fnStore)
	}
	if cfg.ProvisionerMode != "docker" {
		fnHandler.SetK8sClient(k8sClient, cfg.DenoRuntimeImage, cfg.DenoRuntimeSecret)
		fnHandler.SetRuntimeProvisioningURL(cfg.DenoProvisioningURL)
		fnHandler.SetRuntimeEdge(edgePeer(cfg))
		fnHandler.SetRuntimeCiliumFQDN(cfg.FunctionEgressByName())
		fnHandler.SetRuntimeClass(cfg.AppRuntimeClass)
	} else {
		wireSingleHostFunctionRuntime(cfg, fnHandler, singleHostApps)
	}
	fnHandler.SetVault(vc)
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

// newAIActivityHandler serves the MCP activity feed; revoking from it needs
// the platform Postgres store.
func newAIActivityHandler(sqlStore storage.PlatformStore) *handler.AIActivityHandler {
	h := handler.NewAIActivityHandler(sqlStore, sqlStore)
	if revokes, ok := sqlStore.(handler.ActivityRevokeStore); ok {
		h.SetRevokeStore(revokes)
	} else {
		log.Println("WARN: no Postgres platform store — tokens cannot be revoked from the AI activity feed")
	}
	return h
}

// wireProjectCors attaches the per-project browser-origin allowlist store
// (EXC-23). It lives in the platform Postgres; without it the /cors API is
// unavailable and /info reports no origins, so the data plane sends no CORS
// headers rather than guessing.
func wireProjectCors(sqlStore storage.PlatformStore, provHandler *handler.ProvisioningHandler) {
	if corsStore, ok := sqlStore.(storage.ProjectCorsStore); ok {
		provHandler.SetCorsStore(corsStore)
		return
	}
	log.Println("WARN: no Postgres platform store — the per-project CORS allowlist API is unavailable")
}

// wireProjectAuthSettings attaches the per-project auth settings store
// (EXC-367). It lives in the platform Postgres; without it the
// /auth-settings API is unavailable and /info reports the zero value
// (verification off, no site URL) rather than guessing.
func wireProjectAuthSettings(sqlStore storage.PlatformStore, provHandler *handler.ProvisioningHandler) {
	if authStore, ok := sqlStore.(storage.ProjectAuthSettingsStore); ok {
		provHandler.SetAuthSettingsStore(authStore)
		return
	}
	log.Println("WARN: no Postgres platform store — the per-project auth settings API is unavailable")
}

// wireAuthOAuth attaches end-user sign-in (EXC-662). Everything it adds to
// /info and /auth-settings stays off the wire while authoauth and authotp are off.
func wireAuthOAuth(cfg config.AppConfig, sqlStore storage.PlatformStore, vc vaultclient.VaultClient, provHandler *handler.ProvisioningHandler) {
	deps := handler.AuthOAuthDeps{Flags: cfg.Features(), PublicBaseURL: cfg.PublicBaseURL, Audit: sqlStore}
	deps.Providers, _ = sqlStore.(storage.ProjectAuthProviderStore)
	deps.SignIn, _ = sqlStore.(storage.ProjectAuthSignInStore)
	deps.Hooks, _ = sqlStore.(storage.ProjectAuthHookStore)
	deps.MFA, _ = sqlStore.(storage.ProjectAuthMFAStore)
	if vc != nil {
		deps.Secrets = vc
	}
	provHandler.SetAuthOAuth(deps)
}

type provisioningServiceArgs struct {
	cfg              config.AppConfig
	store            storage.InstanceStore
	sqlStore         storage.PlatformStore
	factory          *provisioner.Factory
	k8sClient        k8s.KubeClient
	vc               vaultclient.VaultClient
	dockerClientRef  provisioner.DockerClient
	migrationHistory *service.MigrationHistory
}

// buildProvisioningService wires the central provisioning service plus its
// optional collaborators (backup defaults, credential verifier, etc).
func buildProvisioningService(a provisioningServiceArgs) (*service.ProvisioningService, service.ProjectOperationClaimer) {
	cfg, store, sqlStore, factory := a.cfg, a.store, a.sqlStore, a.factory
	k8sClient, vc, dockerClientRef, migrationHistory := a.k8sClient, a.vc, a.dockerClientRef, a.migrationHistory
	var lifecycleClaimer service.ProjectOperationClaimer
	provSvc := service.NewProvisioningService(store, factory, k8sClient)
	provSvc.SetOrgGuard(newOrgGuard(store, sqlStore))
	wireMaintenanceChoices(provSvc, sqlStore)
	provSvc.SetVault(vc)
	// A rotated password is only good if the database accepts it, and the
	// database is the only thing that can say so.
	provSvc.SetCredentialVerifier(service.NewTenantRoleVerifier())
	// The SELECT-only login and ending sessions on rotation (EXC-675).
	provSvc.SetFeatures(cfg.Features())
	provSvc.SetOrgStore(sqlStore)
	provSvc.SetRestoredSettings(sqlStore)
	provSvc.SetMigrationHistory(migrationHistory)
	provSvc.AllowMySQLCreation(mysqlCreationAllowed(cfg))
	provSvc.SetQueryStats(queryStatsOn(cfg))
	provSvc.SetTierStore(sqlStore)
	provSvc.SetStorageClassPolicy(cfg.TenantStorageClassPolicy())
	provSvc.SetSelfHostedMode(!cfg.IsCloud())
	provSvc.SetCapacityHeadroom(cfg.CapacityHeadroomPercent)
	if cfg.ProvisionerMode == "docker" {
		provSvc.SetDefaultDeploymentMode(domain.ModeDocker)
	} else {
		provSvc.SetDefaultDeploymentMode(domain.ModeK8s)
	}

	// Several control-plane replicas share one platform database, so the
	// lifecycle lease has to be visible to all of them: a per-project
	// Postgres advisory lock, released automatically if the holder's
	// connection dies. Deletion, pause and resume all take it, so one
	// project can only be under one lifecycle operation at a time.
	if pg, ok := sqlStore.(*pgstore.Store); ok {
		lifecycleClaimer = service.NewAdvisoryOperationClaimer(
			pg.LifecycleLock)
		provSvc.SetOperationClaimer(lifecycleClaimer)
		// A deleted project's apps go with it, whether or not hosting is on now.
		provSvc.SetAppPurger(apphost.NewPostgresAppStore(pg.DB()))
		// Kept backups of a deleted project are dated for purging.
		provSvc.SetRetainedBackupStore(pg)
		// A resize is admitted against the plan before the cluster moves (EXC-901).
		provSvc.SetBudgetReserver(pg)
		provSvc.SetProjectCap(planProjectCap(cfg))
		// The attempts at retrying a failed project and their audit outlive a restart (EXC-762).
		provSvc.SetFailedRetry(pg, pg)
	}

	if err := provSvc.SetBackupDefaults(backupDefaults(cfg)); err != nil {
		log.Fatalf("backup target: %v", err)
	}
	provSvc.SetBackupCredentials(buildBackupCredentialIssuer(cfg))
	// Deprovision with confirmDeleteBackups resolves the store through
	// provSvc.BackupStorage() — the same source backups are written with.
	purger := service.NewBackupPurger(provSvc, dockerBackupKeyPrefix, service.AWSObjectDeleterFactory(backupUsePathStyle()))
	// A project's backup records go with its backups (EXC-586).
	purger.SetRecords(sqlStore.BackupRecords())
	provSvc.SetBackupPurger(purger)
	// A database add that a dead process left half built is rolled back so
	// the project is usable and the add can be retried (EXC-426). Each one
	// takes the project's lease, so a live add on another replica is left.
	go func() {
		if ids := provSvc.RecoverInterruptedDatabaseAdds(context.Background()); len(ids) > 0 {
			log.Printf("recovered interrupted database adds: %v", ids)
		}
	}()
	if name := os.Getenv("REALTIME_PUBLICATION_NAME"); name != "" {
		provSvc.SetPublicationName(name)
	}
	if dockerClientRef != nil {
		provSvc.SetDockerClient(dockerClientRef)
	}
	provSvc.SetLokiURL(cfg.LokiURL)
	startLogPlanSweep(context.Background(), cfg, provSvc, k8sClient)
	deletionStore, _ := sqlStore.(logDeletionStore)
	if worker := wireLogDeletion(cfg, deletionStore, provSvc, logDeletionLokiURL(cfg)); worker != nil {
		go worker.Run(context.Background())
	}

	wireNatsCredentialMinter(sqlStore, provSvc)
	return provSvc, lifecycleClaimer
}

// wireNatsCredentialMinter lets provisioning issue project-scoped bus
// credentials (EXC-324). Without a Postgres-backed store there is nowhere to
// persist the hashes, so watchers stay unauthenticated.
func wireNatsCredentialMinter(sqlStore storage.PlatformStore, provSvc *service.ProvisioningService) {
	credStore, ok := sqlStore.(storage.NatsCredentialStore)
	if !ok {
		return
	}
	provSvc.SetNatsCredentialMinter(service.NewNatsCredentialMinter(credStore))
}

// provisioningNatsOptions are the dial options provisioning's own publishers
// use. A configuration error is fatal for the bus, not for the process: the
// publishers are already best-effort.
func provisioningNatsOptions(cfg config.AppConfig) []nats.Option {
	opts, err := natsauth.ClientOptions(cfg.NatsUser, cfg.NatsPassword, cfg.NatsCDCStream)
	if err != nil {
		log.Printf("WARN: NATS client options: %v", err)
		return nil
	}
	return opts
}

// dockerBackupKeyPrefix is where the Docker backup adapter writes a project's
// objects ({prefix}{projectId}/...). The purge derives its prefix from it.
const dockerBackupKeyPrefix = "backups/"

// backupUsePathStyle: path-style ON by default — works for R2, MinIO,
// LocalStack. Operators targeting real AWS S3 set BACKUP_S3_PATH_STYLE=0 to
// flip to virtual-host addressing.
func backupUsePathStyle() bool {
	return os.Getenv("BACKUP_S3_PATH_STYLE") != "0"
}

// backupDefaults is the single place the platform-wide backup object
// store is read from configuration. Backup (provisioning + Docker
// uploader) and restore (K8s adapter via ProvisioningService.BackupStorage)
// all derive from this one value — there is no separate restore default.
func backupDefaults(cfg config.AppConfig) *service.BackupDefaults {
	return &service.BackupDefaults{
		AccessKeyID:     cfg.BackupAccessKeyID,
		SecretAccessKey: cfg.BackupSecretAccessKey,
		Endpoint:        cfg.BackupEndpoint,
		Bucket:          cfg.BackupBucket,
		Region:          cfg.BackupRegion,
	}
}

type handlerDepsArgs struct {
	cfg        config.AppConfig
	store      storage.InstanceStore
	sqlStore   storage.PlatformStore
	k8sClient  k8s.KubeClient
	vc         vaultclient.VaultClient
	localVault *vault.Vault
	// unsealKMS wraps the unseal share at init; nil unless the vault is
	// KMS-unsealed (EXC-485).
	unsealKMS        kmsseal.Encrypter
	provSvc          *service.ProvisioningService
	pgStore          storage.ParameterGroupStore
	migrationHistory *service.MigrationHistory
	dockerClient     provisioner.DockerClient // optional, for Docker-mode backup adapter
	// claimer is the cross-replica lifecycle lease; nil keeps the in-process one.
	claimer service.ProjectOperationClaimer
	// budget holds every volume to the platform's storage budget; nil is unmetered.
	budget *storagebudget.Budget
	// projectDB reaches tenant databases; tracking a function reads its live definition.
	projectDB permissions.ProjectPools
	// singleHostApps runs apps on the Docker or Podman host; nil on Kubernetes or with apps off.
	singleHostApps *dockerapps.Runtime
}

// buildBackupService wires the BackupService with the right adapter
// map for the current deployment mode. K8s adapter is always present.
// Docker adapter is added when both ProvisionerMode=docker and the
// platform has R2/S3 credentials available — without a bucket the
// Docker adapter has nowhere to put bytes, so we keep it out and the
// dispatch returns ErrUnsupportedBackupMode for docker projects until
// the operator finishes wiring credentials.
// wireRestoreVerification gives every backup adapter the probe that proves a
// recovered database answers queries, and the budget its readiness wait runs
// on. A restore is COMPLETED only once that probe has succeeded (EXC-401), so
// an adapter that did not take a probe — or a vault the probe cannot read
// through — is a startup failure, not something to discover on the first
// restore a customer runs.
func wireRestoreVerification(backupSvc *service.BackupService, vc vaultclient.VaultClient, readyTimeout time.Duration, instances storage.InstanceStore) error {
	if vc == nil {
		return errors.New("no vault client: the probe cannot read the credentials a restored project is registered with")
	}
	if err := backupSvc.SetDatabaseProbe(service.NewVaultDatabaseProbe(vc).WithInstances(instances)); err != nil {
		return err
	}
	backupSvc.SetRestoreReadyTimeout(readyTimeout)
	return nil
}

func buildBackupService(
	cfg config.AppConfig,
	store storage.InstanceStore,
	sqlStore storage.PlatformStore,
	k8sClient k8s.KubeClient,
	dockerClient provisioner.DockerClient,
	backupStorage service.BackupStorageSource,
	singleHostMySQL *provisioner.DockerMySQLProvisioner,
) (*service.BackupService, *service.HostMySQLBackupAdapter) {
	var hostMySQL *service.HostMySQLBackupAdapter
	k8sAdapter := service.NewK8sBackupAdapter(k8sClient, backupStorage)
	k8sAdapter.SetInstanceStore(store)
	k8sAdapter.SetPublicDomainSuffix(cfg.DBEndpointDomain)
	k8sAdapter.SetQueryStats(queryStatsOn(cfg))
	if nameLock := innerLockOf(sqlStore); nameLock != nil {
		k8sAdapter.SetNameLock(nameLock)
	}
	adapters := map[domain.DeploymentMode]service.BackupAdapter{
		domain.ModeK8s: k8sAdapter,
	}

	if cfg.ProvisionerMode == "docker" && dockerClient != nil {
		dockerSDK, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{
			Host:              os.Getenv("DOCKER_HOST"),
			CertPath:          os.Getenv("DOCKER_CERT_PATH"),
			TLSVerify:         os.Getenv("DOCKER_TLS_VERIFY") != "",
			BindAddress:       dbBindAddr(cfg),
			Network:           cfg.DockerNetwork,
			FirewallContainer: cfg.HostFirewallContainer,
		})
		if err == nil {
			runner := service.NewDockerBackupRunner(dockerSDK.RawClient())
			defaults := backupDefaults(cfg)
			if defaults.AccessKeyID != "" && defaults.SecretAccessKey != "" && defaults.Endpoint != "" {
				uploader, err := service.NewAWSS3Uploader(context.Background(), service.AWSS3UploaderConfig{
					AccessKeyID:     defaults.AccessKeyID,
					SecretAccessKey: defaults.SecretAccessKey,
					Endpoint:        defaults.Endpoint,
					Region:          defaults.Region,
					UsePathStyle:    backupUsePathStyle(),
				})
				if err == nil {
					dockerAdapter := hostPostgresBackupAdapter(sqlStore.BackupRecords(), mustSingleHostPorts(cfg, sqlStore), store, runner, uploader, defaults.Bucket, dockerClient)
					dockerAdapter.SetQueryStats(queryStatsOn(cfg))
					adapters[domain.ModeDocker] = dockerAdapter
					hostMySQL = hostMySQLBackupAdapter(singleHostMySQL, dockerClient, service.NewDockerStreamer(dockerSDK.RawClient()), uploader, sqlStore.BackupRecords(), defaults.Bucket, store)
				}
			}
		}
	}

	backupSvc := service.NewBackupServiceWithAdapters(store, adapters, cfg.StoragePath)
	if hostMySQL != nil {
		backupSvc.RegisterEngineAdapter(domain.ModeDocker, domain.MySQL, hostMySQL)
	}
	return backupSvc, hostMySQL
}

// buildHandlerDeps constructs every HTTP handler the router needs.
// newOrgHandler builds the org handler and wires the instance store so the
// project-member endpoints can verify a project belongs to the URL's org
// before operating on it (prevents cross-org project-member enumeration).
func newOrgHandler(sqlStore storage.PlatformStore, instances storage.InstanceStore, nodes handler.NodePlacement, planChanged func()) *handler.OrgHandler {
	h := handler.NewOrgHandler(sqlStore, sqlStore)
	configureOrgHandler(h, instances, newOrgGuard(instances, sqlStore), nodes, planChanged)
	h.SetAudit(sqlStore)
	return h
}

// configureOrgHandler is the wiring every org handler gets, shared with the
// router tests so they run the production setup rather than their own.
func configureOrgHandler(h *handler.OrgHandler, instances storage.InstanceStore, guard *orgguard.Guard, nodes handler.NodePlacement, planChanged func()) {
	h.SetInstanceStore(instances)
	h.SetOrgGuard(guard)
	h.SetNodePlacement(nodes)
	h.SetPlanChangeHook(planChanged)
}

// newAlertHandler wires the stores the platform-wide alert reads scope their
// results with; without them the handler refuses rather than answer unscoped.
func newAlertHandler(svc *service.AlertingService, instances storage.InstanceStore, orgs storage.OrgStore) *handler.AlertHandler {
	h := handler.NewAlertHandler(svc)
	h.SetScope(instances, orgs)
	return h
}

func newRequestMetricsHandler(requests *service.RequestMetricsService) *handler.RequestMetricsHandler {
	if requests == nil {
		return nil
	}
	return handler.NewRequestMetricsHandler(requests)
}

// newQueryStatsHandler reads MySQL digests through the shared project pools.
func newQueryStatsHandler(cfg config.AppConfig, store storage.InstanceStore, provSvc *service.ProvisioningService, pools permissions.ProjectPools) *handler.QueryStatsHandler {
	mysqlStats, _ := pools.(service.MySQLStatsOpener)
	return handler.NewQueryStatsHandler(service.NewQueryStatsService(store, provSvc, mysqlStats, cfg.Features()))
}

// queryStatsOn is the slowqueries feature: whether new clusters carry statement statistics.
func queryStatsOn(cfg config.AppConfig) bool {
	return features.Enabled(context.Background(), cfg.Features(), features.SlowQueries)
}

// newSchemaHandler gives the schema browser pools of its own, with the same
// session timeouts as every other tenant pool, so a long query in Studio's
// SQL runner never holds a slot the function scheduler needs.
func newSchemaHandler(cfg config.AppConfig, vc vaultclient.VaultClient, instances storage.InstanceStore) *handler.SchemaHandler {
	pools := projectdb.NewOpener(instances, vc, projectdb.OverridesFromEnv(), projectdb.PoolLimits{
		MaxOpenConns:     cfg.ProjectDBMaxOpenConns,
		MaxPools:         cfg.ProjectDBMaxPools,
		StatementTimeout: cfg.ProjectDBStatementTimeout,
		LockTimeout:      cfg.ProjectDBLockTimeout,
	})
	h := handler.NewSchemaHandler(pools, cfg.ProjectDBStatementTimeout)
	h.SetInstanceStore(instances)
	h.SetLockPolicy(sqlLockPolicy(cfg))
	return h
}

// sqlLockPolicy is how long SQL run from Studio, the REST API or MCP waits
// for a lock, and how often it is retried.
func sqlLockPolicy(cfg config.AppConfig) schema.LockPolicy {
	policy := schema.DefaultLockPolicy()
	policy.Timeout, policy.Retries = cfg.SQLLockTimeout, cfg.SQLLockRetries
	return policy
}

func newAppHandler(cfg config.AppConfig, store storage.InstanceStore, sqlStore storage.PlatformStore,
	disks apphost.DiskLimits, tiers service.TierConfigSource, budget *storagebudget.Budget, restarts handler.AppRestartReader,
	internal *appregistry.Internal, vault vaultclient.VaultClient) *handler.AppHandler {
	plans := service.NewOrgPlanTiers(store, sqlStore)
	h := handler.NewAppHandler(apphost.NewPostgresAppStore(sqlStore.DB()),
		handler.NewProjectSourceLookup(store, plans), appPublicRoute(cfg))
	h.SetDiskLimits(disks)
	h.SetAppLimits(service.NewAppLimits(plans, tiers))
	h.SetStorageBudget(budget)
	h.SetFeatures(cfg.Features())
	h.SetStandbyMax(cfg.Standby.MaxMinutes)
	h.SetRestarts(restarts)
	h.SetInternalRegistry(internal)
	h.SetSecretVault(vault)
	h.SetProxyGuard(newProxyGuard(cfg, sqlStore))
	return h
}

// newProxyGuard refuses proxy and VPN nodes on every app path and records each refusal (EXC-755).
func newProxyGuard(cfg config.AppConfig, audit abuse.AuditWriter) *abuse.AppGuard {
	guard := abuse.NewAppGuard(cfg.Features(), audit)
	if tables, ok := audit.(codeLoadTables); ok {
		guard.WithCodeLoadSink(newCodeLoadReviews(tables, tables, behaviour.Rules{MuteDays: cfg.Behaviour.MuteDays, GrowthFactor: cfg.Behaviour.GrowthFactor}))
	} else {
		log.Printf("app guard: the platform store keeps no review tables; refused environments are audited but not reviewed")
	}
	return guard
}

// newSignupGuard refuses throwaway mail and floods of sign-ups from one network (EXC-755).
func newSignupGuard(cfg config.AppConfig, counter ratelimit.Counter) *abuse.SignupGuard {
	return abuse.NewSignupGuard(cfg.Features(), abuse.NewEmailPolicy(nil), counter, cfg.SignupsPerHour)
}

func newAppSecretHandler(cfg config.AppConfig, sqlStore storage.PlatformStore, vc vaultclient.VaultClient) *handler.AppSecretHandler {
	h := handler.NewAppSecretHandler(apphost.NewPostgresAppStore(sqlStore.DB()), vc)
	h.SetProxyGuard(newProxyGuard(cfg, sqlStore))
	return h
}

func newAppDeployHandler(deploys handler.AppDeployer, flags features.Flags, deployWait time.Duration) *handler.AppDeployHandler {
	h := handler.NewAppDeployHandler(deploys)
	h.SetFeatures(flags)
	h.SetDeployWait(deployWait)
	return h
}

func buildHandlerDeps(a handlerDepsArgs) *handlerDeps {
	cfg, store, sqlStore := a.cfg, a.store, a.sqlStore
	k8sClient, vc, localVault := a.k8sClient, a.vc, a.localVault
	provSvc, pgStore := a.provSvc, a.pgStore
	// Every limit that guards against abuse counts here, so replicas share one budget.
	// In front of it each pod remembers which budgets it has seen spent, so a flood on one key
	// stops costing the database a call per request.
	rateTable := ratelimit.NewPostgres(sqlStore.DB())
	rateCounter := ratelimit.NewPrefiltered(rateTable)

	metricsSvc := service.NewMetricsService(store, k8sClient, cfg.StoragePath)
	metricsSvc.SetTierLimits(provSvc.TierConfig)
	appRuntime := appRuntimeFor(k8sClient, a.singleHostApps)
	appEnv := service.NewAppEnvResolver(vc, store)
	appEnv.SetFeatures(cfg.Features())
	appDeploySvc := service.NewAppDeployService(
		apphost.NewPostgresAppStore(sqlStore.DB()), apphost.NewPostgresDeployStore(sqlStore.DB()).WithClaimDB(heartbeatDB(sqlStore)),
		appRuntime, store, appEnv, appRenderOptions(cfg))
	wireAppLifecycle(appDeploySvc, a.claimer, vc)
	appDeploySvc.SetProxyGuard(newProxyGuard(cfg, sqlStore))
	appDeploySvc.SetOrgGuard(newOrgGuard(store, sqlStore))
	appDeploySvc.SetContainerGate(newTrustGate(cfg, store, sqlStore))
	wireAppFreeLimits(cfg, appDeploySvc, store, sqlStore, egressCapsOf(cfg, sqlStore))
	appDeploySvc.SetPlanTiers(service.NewOrgPlanTiers(store, sqlStore))
	appDeploySvc.SetNamespaceQuotaTiers(provSvc)
	provSvc.SetProjectQuotaSync(appDeploySvc.SyncProjectQuota)
	wireProjectWorkloadStop(cfg, k8sClient, provSvc, appDeploySvc)
	wireSingleHostTeardown(a.singleHostApps, provSvc, appDeploySvc)
	appDiskLimits := service.NewAppDiskLimits(service.NewOrgPlanTiers(store, sqlStore), provSvc)
	appDeploySvc.SetDiskLimits(appDiskLimits)
	appDeploySvc.SetDiskJobs(k8s.DiskJobOptions{Image: cfg.AppDiskToolsImage, RuntimeClass: cfg.AppRuntimeClass, Timeout: appDiskJobTimeout})
	appDeploySvc.SetCapacityHeadroom(cfg.CapacityHeadroomPercent)
	appDeploySvc.SetStandbyLimits(cfg.Standby.DefaultMinutes, cfg.Standby.MaxMinutes)
	appDomainSvc := buildAppDomainService(cfg, sqlStore.DB(), appRuntime, store, appDeploySvc)
	backupSvc, hostMySQLBackups := buildBackupService(a.cfg, store, sqlStore, k8sClient, a.dockerClient, provSvc, provSvc.SingleHostMySQL())
	mysqlBackups := registerMySQLBackups(backupSvc, provSvc.MySQLProvisioner(), k8sClient, store, provSvc, sqlStore.BackupRecords(), innerLockOf(sqlStore))
	// A restore finishes the way a provision does: the adapters hand the
	// recovered database to the provisioning service's registration path
	// (EXC-366) instead of writing a half-project row themselves.
	backupSvc.SetProjectRegistrar(provSvc)
	startBackupRecordSync(cfg, leaderLock(sqlStore, backupRecordSyncLockID), sqlStore.BackupRecords(), store, backupSvc)
	// A restore creates a project, so it is metered against the organisation's
	// tier limit exactly as a provision is (EXC-421).
	backupSvc.SetOrgProjectCapacity(provSvc)
	backupSvc.SetRestorePlanSource(provSvc)
	backupSvc.SetBackupCredentials(provSvc.BackupCredentials())
	if err := wireRestoreVerification(backupSvc, vc, cfg.RestoreReadyTimeout, store); err != nil {
		log.Fatalf("restore verification: %v", err)
	}
	shareHostMySQLRunLock(hostMySQLBackups, sqlStore)
	startHostMySQLBackups(hostMySQLBackups, store, leaderLock(sqlStore, hostMySQLBackupLockID))
	startMySQLBinlogShipping(cfg.Features(), leaderLock(sqlStore, mysqlBinlogShipLockID), mysqlBackups, hostMySQLBackups, store)
	startMySQLBackupWaitSweep(leaderLock(sqlStore, mysqlBackupWaitLockID), provSvc.MySQLProvisioner(), store)
	perfSvc := service.NewPerformanceService(store, k8sClient)
	auditSvc := service.NewAuditService(store, k8sClient, provSvc)
	// Snapshot exports stay Kubernetes-only: no engine for the connector.
	snapshotSvc := buildSnapshotService(cfg, lifecycleLockOf(sqlStore), store, k8sClient, buildDocumentConnector(k8sClient, nil, vc, store))
	migrationSvc := service.NewMigrationService(store, vc, a.migrationHistory).WithLockPolicy(sqlLockPolicy(cfg))
	alertSvc := service.NewAlertingService(cfg.StoragePath)
	provSvc.SetSchemaAlerts(alertSvc)
	requestMetricsSvc := newRequestMetricsService(cfg, sqlStore, store)
	requestTotals := metricsEndpointTotals(cfg, sqlStore)
	if requestMetricsSvc != nil && requestTotals != nil {
		requestMetricsSvc.SetTotals(requestTotals)
	}
	emailSender := buildEmailSender(cfg)
	hostMonitoringHandler := wireHostMonitoring(hostMonitoringDeps{cfg: cfg, sqlStore: sqlStore, instances: store,
		docker: a.dockerClient, vault: vc, mail: emailSender, metrics: metricsSvc, alerts: alertSvc, provisioning: provSvc})
	if shipper := wireHostLogs(hostLogDeps{cfg: cfg, sqlStore: sqlStore, instances: store, provisioning: provSvc}); shipper != nil {
		go shipper.Run(context.Background())
	}
	stopMetricsHistory := wireMetricsHistory(cfg, sqlStore, k8sClient, metricsSvc, alertSvc, requestMetricsSvc, emailSender)
	watchInfraNames(sqlStore, newInfraNamesAlerts(alertSvc, adminAlertNotifier(cfg, sqlStore, emailSender, alertSvc)))
	startPoolPressureMonitor(cfg, sqlStore, alertSvc, emailSender)
	startContainerParity(sqlStore, alertSvc, adminAlertNotifier(cfg, sqlStore, emailSender, alertSvc), provSvc)
	startHostPostgresWAL(backupSvc.DockerPostgres(), store, hostWALAlertsOf(cfg, sqlStore, alertSvc, emailSender), leaderLock(sqlStore, hostPostgresWALLockID))
	setupSvc := service.NewOperatorSetupService(k8sClient)
	logDrainSvc := newLogDrainService(cfg, sqlStore, vc, provSvc)

	storageSvc := buildStorageService(cfg, sqlStore)
	var storageHandler *handler.StorageHandler
	if storageSvc != nil {
		// A deleted project's files are cleared by the teardown itself:
		// afterwards no row, bucket or endpoint names them. Left unwired when
		// R2 is not configured, so the teardown carries no purge step.
		provSvc.SetObjectPurger(storageSvc)
		storageHandler = handler.NewStorageHandler(storageSvc, store)
		// Phase 10: ctx.storage internal routes share the Deno runtime
		// secret. Empty value disables the routes (all calls 401).
		storageHandler.SetRuntimeSecret(cfg.DenoRuntimeSecret)
		// Resumable/multipart uploads (tus) over the same R2 backend. Skipped
		// silently when R2 isn't configured (TusComposer returns nil).
		if err := storageHandler.EnableResumableUploads(storageSvc.TusComposer()); err != nil {
			log.Printf("WARN: resumable uploads disabled: %v", err)
		} else {
			log.Printf("INFO: resumable (tus) uploads enabled at /api/projects/{projectId}/storage/tus")
		}
	}
	emailTokensHandler := handler.NewEmailTokensHandler(
		sqlStore.DB(),
		emailSender,
		sqlStore,
		cfg.StudioURL,
		cfg.EmailProductName,
	)
	emailTokensHandler.SetRateCounter(rateCounter)
	emailVerifier := handler.NewEmailVerifier(sqlStore, emailSender, cfg.StudioURL, cfg.EmailProductName)
	emailVerifier.SetRateCounter(rateCounter)
	if !emailVerifier.Available() {
		log.Println("WARN: no email provider — Studio sign-up is refused until one is configured")
	}
	emailTokensHandler.SetVerifier(emailVerifier)
	emailTokensHandler.SetSessionStore(sqlStore)

	var promClient *handler.PromClient
	if cfg.PromURL != "" {
		promClient = handler.NewPromClient(cfg.PromURL)
	}
	adminHandler := handler.NewAdminHandler(provSvc, store, sqlStore, sqlStore, k8sClient, cfg.LokiURL, promClient)
	adminHandler.SetProjectFacts(pgstore.NewAdminConsole(sqlStore.DB()).ProjectFacts)
	tierHandler := handler.NewTierHandler(sqlStore)
	tierHandler.SetNodePlacement(provSvc)
	tierHandler.SetFeatures(cfg.Features())
	planChanged := onPlanChange(appDeploySvc)
	tierHandler.SetPlanChangeHook(planChanged)

	authHandler := handler.NewAuthHandler(sqlStore, sqlStore)
	authHandler.SetAccountFailureCap(cfg.LoginAccountFailureCap)
	authHandler.SetOrgStore(sqlStore)
	authHandler.SetOrgGuard(newOrgGuard(store, sqlStore))
	authHandler.SetAuditLog(sqlStore)
	studioMFAHandler := handler.NewStudioMFAHandler(sqlStore, vc, authHandler)
	authHandler.SetStudioMFA(studioMFAHandler)
	authHandler.SetRateCounter(rateCounter)
	authHandler.SetSignupGuard(newSignupGuard(cfg, rateCounter))
	authHandler.SetInstanceStore(store)
	authHandler.SetInviteOnly(cfg.RegistrationMode == "invite")
	authHandler.SetSetupTokenStore(sqlStore)
	authHandler.SetEmailVerifier(emailVerifier)
	creditsService := buildCreditsService(cfg, sqlStore)
	wireCreditSignup(cfg, creditsService, authHandler, emailVerifier)
	if cfg.IsCloud() {
		// Self-hosted keeps its one default org; cloud accounts each get a
		// personal one when they sign in (EXC-553).
		authHandler.SetPersonalOrgs(sqlStore)
	}
	setUpFirstAdminToken(cfg, sqlStore)
	adoptBootstrapServiceToken(cfg, sqlStore)
	ceilings, err := config.LoadServiceTokenCeilings()
	if err != nil {
		log.Fatalf("service token ceilings: %v", err)
	}
	authHandler.SetServiceTokenCeilings(ceilings)
	authHandler.SetAccessKeyFlags(cfg.Features())

	var vaultHandler *handler.VaultHandler
	if localVault != nil {
		vaultHandler = handler.NewVaultHandler(localVault)
		// The engine and the auth service fetch tenant credentials here; a
		// project the platform must not serve must not answer (EXC-401).
		vaultHandler.SetInstanceStore(store)
		vaultHandler.SetFeatures(cfg.Features())
		vaultHandler.SetServingGuard(newOrgGuard(store, sqlStore))
		// A human caller's read is bound to the project the path names, which
		// needs the membership lookup as well as the project row (EXC-418).
		vaultHandler.SetOrgStore(sqlStore)
		if a.unsealKMS != nil {
			vaultHandler.SetUnsealKMS(a.unsealKMS, cfg.VaultUnseal.KMSKeyID)
		}
		// Key-material calls are audited and bounded per address (EXC-579).
		vaultHandler.SetAuditLog(sqlStore)
		vaultHandler.SetLifecycleRateLimit(sharedLimit(rateCounter, "vault-lifecycle", custommw.PerIP, vaultLifecycleCallsPerMinute, time.Minute))
		vaultHandler.SetUnsealProvider(effectiveUnsealProvider(cfg.VaultUnseal))
	}

	realtimeHandler := handler.NewRealtimeHandler(sqlStore, sqlStore, vc)
	if name := os.Getenv("REALTIME_PUBLICATION_NAME"); name != "" {
		realtimeHandler.SetPublicationName(name)
	}
	provHandler := handler.NewProvisioningHandler(provSvc, sqlStore)
	provHandler.SetAuditLog(sqlStore)
	provHandler.SetActivityStore(sqlStore)
	suspendedOwners := pgstore.NewAdminConsole(sqlStore.DB()).OwnerSuspendedOrgs
	provHandler.SetSuspendedOrgs(suspendedOwners)
	provHandler.SetServingGuard(newOrgGuard(store, sqlStore))
	provHandler.SetAuthHookDeny(cfg.ExtraDenyPrefixes())
	wireProjectCors(sqlStore, provHandler)
	wireProjectAuthSettings(sqlStore, provHandler)
	wireAuthOAuth(cfg, sqlStore, vc, provHandler)
	activityRecorder := service.NewActivityRecorder(service.ActivityRecorderConfig{Store: sqlStore})
	// Newly registered projects (provisioned or restored) get a last-seen
	// marker straight away so idle-pause never sees them as stale.
	provSvc.SetActivityRecorder(activityRecorder)

	internalRegistry, err := newInternalRegistry(cfg, vaultSecrets(vc))
	if err != nil {
		log.Fatalf("internal registry (APP_REGISTRY_HOST): %v", err)
	}
	registryCreds := registryCredentials(vc, store, appRuntime)
	if registryCreds != nil {
		registryCreds.SetInternalRegistry(internalRegistry)
	}
	withRegistryCredentials(appDeploySvc, registryCreds)
	appDeploySvc.SetInternalRegistry(internalRegistry)
	if origins, ok := sqlStore.(storage.ProjectCorsEditor); ok {
		appDeploySvc.SetCorsOriginReleaser(origins)
	}
	imageRegistry := imagedigest.NewResolverWithRoutes(cfg.ExtraDenyPrefixes(), imageRegistryRoutes(cfg))
	appDeploySvc.SetImageResolver(imageRegistry)
	if cfg.ProvisionerMode != "docker" {
		// A single host asks its engine for the image's VOLUMEs instead (dockerapps.Runtime).
		appDeploySvc.SetImageVolumes(imageRegistry)
	}
	appDeploySvc.SetLocalRegistries(cfg.AppLocalRegistries)
	appDeploySvc.SetFeatureFlags(cfg.Features())
	appNetworkSvc := newAppNetworkService(sqlStore, store, appRuntime, a.claimer)
	schemaHandler := newSchemaHandler(cfg, vc, store)
	backfillHandler := newBackfillHandler(context.Background(), cfg, schemaHandler, sqlStore.DB())
	sitesSvc := newSitesService(cfg, sqlStore, service.NewSiteLimits(service.NewOrgPlanTiers(store, sqlStore), provSvc), a.claimer, siteSecretReader(vc))
	startHostnameSweep(context.Background(), sitesSvc, service.NewLeadership(leaderLock(sqlStore, hostnameSweepLockID)))
	startServerSitesSweep(context.Background(), sitesSvc, sqlStore)
	startPreviewSweep(context.Background(), sitesSvc, service.NewLeadership(leaderLock(sqlStore, previewSweepLockID)))
	provSvc.SetSitePurger(sitesSvc)
	provSvc.SetSiteRouter(sitesSvc)
	appRegistry, err := newAppRegistryParts(cfg, sqlStore, store, internalRegistry)
	if err != nil {
		log.Fatalf("internal registry (APP_REGISTRY_URL): %v", err)
	}
	builds := newSiteBuilds(siteBuildArgs{cfg: cfg, sqlStore: sqlStore, kube: k8sClient, vault: vc, sites: sitesSvc,
		limits:  service.NewSiteBuildLimits(service.NewOrgPlanTiers(store, sqlStore), provSvc),
		members: custommw.DeployTokenStanding{Users: sqlStore, Instances: store, Orgs: sqlStore}, docker: a.dockerClient,
		apps: appBuildArgs{internal: internalRegistry, registry: appRegistry, deploys: appDeploySvc,
			apps: apphost.NewPostgresAppStore(sqlStore.DB()), limits: service.NewAppBuildLimits(service.NewOrgPlanTiers(store, sqlStore), provSvc),
			platformDB: sqlStore.DB(), vault: vc, previews: appPreviewArgs{apps: apphost.NewPostgresAppStore(sqlStore.DB()),
				limits: service.NewAppPreviewLimits(service.NewOrgPlanTiers(store, sqlStore), provSvc),
				gate:   newTrustGate(cfg, store, sqlStore), route: appPublicRoute(cfg), origins: projectCorsList(sqlStore),
				leadership: service.NewLeadership(leaderLock(sqlStore, appPreviewSweepLockID)),
				standing:   apppreviews.NewProjectStanding(newOrgGuard(store, sqlStore), store, containerFinderOf(sqlStore))}}})
	adminConsole, suspensions := buildAdminConsole(cfg, sqlStore, appRuntime, appDeploySvc, emailSender, a.provSvc)
	notices := wireNotices(sqlStore)
	adminConsole.SetNotices(notices)
	// Revoking an org suspends its owner through the same operation the console uses.
	adminHandler.SetOwnerSuspender(suspensions)
	if teardown, ok := sqlStore.(handler.ContainerTeardownStore); ok {
		adminHandler.SetContainerTeardown(teardown, stuckServiceRemover{apps: appDeploySvc, sites: sitesSvc})
	}
	// A suspension also takes the account's sites, functions and public database
	// ports offline (EXC-845); the database endpoint step joins in runServer.
	servingGuard := newOrgGuard(store, sqlStore)
	suspensions.AddServingSteps(service.NewSuspendedSites(sitesSvc, store, servingGuard), service.NewSuspendedWorkloads(appDeploySvc, store, servingGuard))
	oauthHandler, trustVerify := buildStudioOAuthHandlers(cfg, vc, sqlStore, authHandler)
	studioMFAHandler.SetAfterSignIn(oauthHandler.AfterSecondStep)
	return &handlerDeps{
		stopMetricsHistory:    stopMetricsHistory,
		orgGuard:              newOrgGuard(store, sqlStore),
		containerFinder:       containerFinderOf(sqlStore),
		containerReplicas:     containerReplicasOf(sqlStore),
		containerProjects:     buildContainerProjects(sqlStore, a.provSvc),
		trustGate:             newTrustGate(cfg, store, sqlStore),
		suspensions:           suspensions,
		appRegistry:           appRegistry,
		siteBuilds:            builds,
		provHandler:           provHandler,
		replicaHandler:        handler.NewReplicaHandler(a.provSvc, sqlStore),
		dbAllowListHandler:    newDBAllowListHandler(sqlStore),
		dbBansHandler:         newDBBansHandler(sqlStore),
		sdkKeysHandler:        handler.NewSDKKeysHandler(buildSDKKeyManager(cfg, vc), store, sqlStore, sqlStore),
		aiActivityHandler:     newAIActivityHandler(sqlStore),
		endUsersHandler:       handler.NewEndUsersHandler(buildEndUserManager(cfg, vc), store, sqlStore, sqlStore),
		metricsHandler:        handler.NewMetricsHandler(metricsSvc),
		backupHandler:         newBackupHandler(backupSvc, sqlStore),
		perfHandler:           handler.NewPerformanceHandler(perfSvc),
		queryStatsHandler:     newQueryStatsHandler(cfg, store, provSvc, a.projectDB),
		requestMetricsHandler: newRequestMetricsHandler(requestMetricsSvc),
		auditHandler:          handler.NewAuditHandler(auditSvc),
		snapshotHandler:       handler.NewSnapshotHandler(snapshotSvc),
		trustedOrigins:        custommw.TrustedOrigins(cfg.StudioURL, cfg.CORSOrigins, cfg.AdminOrigin()),
		migrationHandler:      handler.NewMigrationHandler(migrationSvc),
		alertHandler:          newAlertHandler(alertSvc, store, sqlStore),
		setupHandler:          handler.NewSetupHandler(setupSvc),
		pgHandler:             handler.NewParameterGroupHandler(pgStore),
		emailTokensHandler:    emailTokensHandler,
		storageHandler:        storageHandler,
		s3KeysHandler:         wireS3Keys(cfg, newS3Keys(sqlStore, store, vc, storageSvc), sqlStore, provSvc),
		documentsHandler:      buildDocumentBrowser(k8sClient, a.dockerClient, vc, store),
		adminHandler:          adminHandler,
		adminConsoleHandler:   adminConsole,
		adminAttentionHandler: attentionHandler(pgstore.NewAdminConsole(sqlStore.DB()), a.singleHostApps),
		adminBehaviourHandler: newAdminBehaviourHandler(cfg, sqlStore),
		adminSigningKeys:      newAdminSigningKeysHandler(cfg, vc, sqlStore),
		tenantsAdminHandler:   newTenantContainersHandler(a.dockerClient),
		abuseTriageHandler:    newAbuseTriageHandler(cfg, sqlStore, triageMailerOf(cfg, sqlStore, emailSender)),
		adminAnalyticsHandler: handler.NewAdminAnalyticsHandler(pgstore.NewAdminConsole(sqlStore.DB()), cfg.Features()),
		adminNetworkHandler:   handler.NewAdminNetworkHandler(newAttackView(cfg, pgstore.NewAdminConsole(sqlStore.DB())), cfg.Features()),
		dbIsolationHandler:    handler.NewAdminDBIsolationHandler(newDBIsolationAPI(cfg), sqlStore, cfg.Features()),
		adminAudit:            wireAdminAudit(sqlStore),
		noticeHandler:         notices,
		authHandler:           authHandler,
		studioMFAHandler:      studioMFAHandler,
		oauthHandler:          oauthHandler,
		trustVerifyHandler:    trustVerify,
		ssoHandler:            buildSSOProvidersHandler(cfg, vc, sqlStore),
		svcAcctHandler:        handler.NewServiceAccountHandler(sqlStore, sqlStore, sqlStore),
		orgHandler:            newOrgHandler(sqlStore, store, provSvc, planChanged),
		credits:               creditsService,
		creditsHandler:        newCreditsHandler(cfg, creditsService, sqlStore),
		planBudgetHandler:     newPlanBudgetHandler(sqlStore),
		retainedBackups:       newRetainedBackupsHandler(sqlStore),
		vaultHandler:          vaultHandler,
		schemaHandler:         schemaHandler,
		backfillHandler:       backfillHandler,
		tableImportHandler:    newTableImportHandler(cfg, schemaHandler, store, sqlStore),
		realtimeHandler:       realtimeHandler,
		permissionHandler:     newPermissionHandler(cfg, sqlStore, store, a.projectDB),
		advisorsHandler:       handler.NewAdvisorsHandler(advisors.NewService(a.projectDB, sqlStore.Permissions(), advisors.Options{})),
		appHandler:            newAppHandler(cfg, store, sqlStore, appDiskLimits, provSvc, a.budget, appDeploySvc, internalRegistry, vc),
		registryToken:         newRegistryTokenHandler(internalRegistry, store),
		internalRegistry:      internalRegistry,
		internalRegistryH:     newInternalRegistryHandler(internalRegistry, vaultSecrets(vc), store, appRuntime),
		siteHandler:           newSiteHandler(sitesSvc, sqlStore, store),
		siteDeployTokens:      sitesSvc,
		storageBudgetH:        handler.NewStorageBudgetHandler(a.budget),
		appSecretHandler:      newAppSecretHandler(cfg, sqlStore, vc),
		appDeploySvc:          appDeploySvc,
		appDeployHandler:      newAppDeployHandler(appDeploySvc, cfg.Features(), cfg.DeployWait),
		registryCredHandler:   newRegistryCredentialHandler(registryCreds),
		appLogHandler: handler.NewAppLogHandler(service.NewAppLogService(
			apphost.NewPostgresAppStore(sqlStore.DB()), store, appRuntime)),
		appDomainSvc:      appDomainSvc,
		appDomainHandler:  newAppDomainHandler(appDomainSvc),
		appNetworkHandler: newAppNetworkHandler(appNetworkSvc),
		appTemplateHandler: newAppTemplateHandler(appTemplateArgs{
			sqlStore: sqlStore, projects: store, deployer: appDeploySvc, tiers: provSvc, disks: appDiskLimits,
			budget: a.budget, network: appNetworkSvc, vault: vc, claimer: a.claimer, flags: cfg.Features(),
			gate: newTrustGate(cfg, store, sqlStore),
		}),
		tierHandler:      tierHandler,
		pgCatalogHandler: handler.NewPostgresCatalogHandler(cfg.DocumentDBEnabled),
		capDeps: &capacityDeps{
			k8sClient:       k8sClient,
			store:           store,
			headroomPercent: cfg.CapacityHeadroomPercent,
			// Same store-backed resolver admission uses, so the capacity report
			// reflects admin edits to tier_configs without a redeploy.
			resolveTier: provSvc.TierConfig,
		},
		rateTable:              rateTable,
		rlUnauth:               sharedLimit(rateCounter, "unauth", custommw.PerIP, 30, time.Minute),
		rlStatus:               sharedLimit(rateCounter, "status-reads", custommw.PerIP, statusReadsPerMinute, time.Minute),
		rlAuthed:               custommw.RateLimit(custommw.PerUser, 600, time.Minute),
		rlDataPlane:            custommw.RateLimit(custommw.PerProjectAndUser, 120, time.Second),
		rlMailSend:             sharedLimit(rateCounter, "mail-send", custommw.PerUser, 5, time.Hour),
		rlTokenCreate:          newTokenCreateLimiter(rateCounter),
		keyFailureGuard:        auth.NewKeyFailureGuard(rateCounter, accessKeyFailureBudget, auth.KeyFailureWindow),
		rlTrustVerify:          custommw.RateLimit(custommw.PerUser, trustVerifyBudget, time.Minute),
		rlOrgCreate:            newOrgCreateLimiter(rateCounter),
		rlMetricsScrape:        newMetricsScrapeLimiter(),
		metricsKeysHandler:     newMetricsKeysHandler(sqlStore),
		metricsEndpointHandler: newMetricsEndpointHandler(sqlStore, requestTotals),
		hostMonitoringHandler:  hostMonitoringHandler,
		logDrainsHandler:       newLogDrainsHandler(logDrainSvc, sqlStore),
		logForwarderHandler:    newLogForwarderHandler(logDrainSvc, cfg.LogForwarderToken),
		dbReadAddressHandler:   newDBReadAddressHandler(sqlStore),
		mcpAudit:               sqlStore,
		mcpConfirms:            mcpConfirmStoreOf(sqlStore),
		features:               cfg.Features(),
		activity:               custommw.ProjectActivity(activityRecorder),
		emailSender:            emailSender,
		alerts:                 alertSvc,
		storageSvc:             storageSvc,
		// EXC-11: server-to-server mail relay for excalibase-auth. Its
		// authorization is the capability gate, wired at the mount below.
		internalEmail: newInternalEmailHandler(emailSender, cfg.Features(), sqlStore),
	}
}

// newInternalEmailHandler wires the relay; sign-in mails need the platform
// store's project names and daily budget, so a store without them refuses
// sign-in mail.
func newInternalEmailHandler(sender email.Sender, flags features.Flags, platform storage.PlatformStore) *handler.InternalEmailHandler {
	relay := handler.NewInternalEmailHandler(sender)
	if source, ok := platform.(handler.SignInMailSource); ok {
		relay.WithSignInMail(flags, source)
	}
	return relay
}

// routerStores is the slice of the platform store the router itself needs:
// token lookup for ExtractAuth and org membership for the project gates.
// Narrow on purpose so the authz tests can drive the real mounts with fakes.
type routerStores interface {
	auth.TokenLookup
	storage.OrgStore
}

// creditTermsBody is the terms a sign-up box links and records.
type creditTermsBody struct {
	TermsVersion string `json:"termsVersion"`
	TermsURL     string `json:"termsUrl"`
	// BillingStartsAt (RFC3339, UTC) is announced to Studio only while it is still ahead: the
	// date usage billing begins. Absent when none is set or it has passed.
	BillingStartsAt string `json:"billingStartsAt,omitempty"`
}

// serveConfig answers what the studio must know before login: the deployment
// mode, and whether app hosting is mounted so it never links to a 404.
func serveConfig(cfg config.AppConfig, flags features.Flags) http.HandlerFunc {
	return serveConfigAt(cfg, flags, time.Now)
}

// serveConfigAt is serveConfig with the clock the billing announcement is judged on.
func serveConfigAt(cfg config.AppConfig, flags features.Flags, now func() time.Time) http.HandlerFunc {
	type configBody struct {
		DeploymentMode string `json:"deploymentMode"`
		AppHosting     bool   `json:"appHosting"`
		// Sites is whether this install can publish sites (EXC-353).
		Sites bool `json:"sites"`
		// SiteGitBuilds is git builds switched on (EXC-354); single-host then answers why it offers none.
		SiteGitBuilds bool `json:"siteGitBuilds"`
		CustomDomains bool `json:"customDomains"`
		// SiteCustomDomains is whether sites may take custom domains (EXC-614).
		SiteCustomDomains bool `json:"siteCustomDomains"`
		// Features is what ships dark and whether it is on (EXC-554).
		Features map[string]bool `json:"features"`
		// The public API base Studio's connect snippets point at (the SDK's url).
		APIURL string `json:"apiUrl"`
		// AdminHost is where the operator console is also served (EXC-757).
		AdminHost string `json:"adminHost,omitempty"`
		// AdminConsole is false when the console is switched off, so Studio hides it.
		AdminConsole bool `json:"adminConsole"`
		// Credits is the credit terms Studio's sign-up box asks about; absent while credits are off (EXC-866).
		Credits *creditTermsBody `json:"credits,omitempty"`
		// SupportEmail is where a customer writes to add credit or appeal; the same address the mails give.
		SupportEmail string `json:"supportEmail,omitempty"`
		// SingleHost is true on a Docker/Podman install, which runs one copy of each database (ADR 0038).
		SingleHost bool `json:"singleHost,omitempty"`
		// Functions is false on an install with no function runtime, so Studio says so instead of offering a deploy (EXC-965).
		Functions bool `json:"functions"`
		// StandbyMaxMinutes is the longest an app may keep its old copies warm after a blue-green switch (EXC-918).
		StandbyMaxMinutes int `json:"standbyMaxMinutes"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		body := configBody{DeploymentMode: cfg.DeploymentMode, AppHosting: cfg.AppHostingEnabled, Sites: cfg.SitesAvailable(),
			SiteGitBuilds: cfg.SiteGitBuildsOn(),
			CustomDomains: customDomainsOn(cfg), SiteCustomDomains: cfg.SitesCustomDomainsAvailable(), Features: reportedFeatures(cfg, features.Snapshot(r.Context(), flags)),
			APIURL: strings.TrimRight(cfg.PublicBaseURL, "/"), AdminHost: cfg.AdminHost, AdminConsole: !cfg.AdminConsoleDisabled(), SupportEmail: cfg.SupportEmail,
			SingleHost: cfg.ProvisionerMode == "docker", Functions: cfg.FunctionsAvailable(), StandbyMaxMinutes: standbyMaxMinutes(cfg)}
		if features.Enabled(r.Context(), flags, features.Credits) {
			body.Credits = &creditTermsBody{TermsVersion: cfg.Credits.TermsVersion, TermsURL: cfg.Credits.TermsURL, BillingStartsAt: announcedBillingStart(cfg, now())}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			log.Printf("write /api/config: %v", err)
		}
	}
}

// standbyMaxMinutes is the install's longest standby, or the built-in one when none is loaded.
func standbyMaxMinutes(cfg config.AppConfig) int {
	if cfg.Standby.MaxMinutes > 0 {
		return cfg.Standby.MaxMinutes
	}
	return config.DefaultStandbyMaxMinutes
}

// poolGuardWait is how long a request waits for a platform-database
// connection to free up before the router answers 503.
const poolGuardWait = 2 * time.Second

// requestDeadline bounds ordinary requests, and with them every platform
// database call they make; long-lived routes are exempt (RequestDeadline).
const requestDeadline = 2 * time.Minute

// bodyDeadline is how long a client has to send a whole request body on the routes outside
// longRoutes. It is first in the chain so the connection is still the server's own.
const bodyDeadline = time.Minute

// buildRouter wires the chi router with global middleware and mounts every
// API subtree. The per-subtree mounting is delegated to focused helpers so
// this top-level remains a manifest of which features are exposed.
func buildRouter(cfg config.AppConfig, sqlStore routerStores, store storage.InstanceStore, d *handlerDeps) *chi.Mux {
	r := chi.NewRouter()
	if keys := databaseKeyResolver(sqlStore); keys != nil {
		r.Use(custommw.ResolveDatabaseID(keys))
	}
	r.Use(custommw.BodyDeadline(bodyDeadline))
	r.Use(custommw.RedactQueryParams(accessLogRedactedParams...))
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	// The console's hostname and Cloudflare Access fence come before anything
	// that would act on the request (EXC-757).
	r.Use(adminaccess.Gate(adminGate(cfg, d)))
	r.Use(metrics.Middleware)
	r.Use(custommw.SecurityHeaders)
	// A project's public functions answer CORS from that project's own
	// allowlist (the handler does it); the Studio list is for everything else.
	r.Use(custommw.ExceptPathPrefix("/functions/v1/", custommw.ExceptPathPrefix("/storage/v1/", custommw.CORS(cfg.CORSOrigins))))
	r.Use(custommw.RequireTrustedOriginForCookies(custommw.TrustedOrigins(cfg.StudioURL, cfg.CORSOrigins, cfg.AdminOrigin())))
	if pool, ok := sqlStore.(interface{ DB() *sql.DB }); ok {
		// An exhausted platform pool answers 503 fast instead of hanging every request.
		r.Use(custommw.PoolGuard(pool.DB().Stats, poolGuardWait))
	}
	r.Use(custommw.EndStreamsOnShutdown(d.streams.Done()))
	r.Use(custommw.RequestDeadline(requestDeadline))
	// Failed access-key attempts spend a shared per-network budget (EXC-763); a valid key spends nothing.
	r.Use(auth.ExtractAuthGuarded(sqlStore, d.keyFailureGuard))
	// A site deploy token (EXC-620) reaches only its own site's deploys.
	r.Use(custommw.SiteDeployTokenGate(d.siteDeployTokens, sqlStore))
	// A metrics key (EXC-657) reaches only its own project's metrics endpoint.
	r.Use(custommw.MetricsKeyGate)
	// Capability tokens (the platform's own service principals) are
	// default-deny: mounted here, the gate covers every route including ones
	// added later. Human PATs and sessions pass straight through.
	r.Use(custommw.CapabilityGate)

	// Scrapes come from inside the cluster; the edge never reaches /metrics.
	r.Group(func(r chi.Router) {
		r.Use(custommw.RequireInternalListener)
		handler.RegisterPrometheusHandler(r)
	})

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("ok"))
	})
	r.Get("/readyz", readyzHandler(d.ready))
	r.Get("/api/config", serveConfig(cfg, d.features))
	// Cluster CPU and memory, platform-wide tier counts and raw runtime errors
	// are the operator's, not any signed-in customer's.
	r.Get("/api/capacity", auth.RequireAuth(auth.RequirePermission(auth.PermViewAny)(
		http.HandlerFunc(d.capDeps.serveCapacity))).ServeHTTP)

	mountProvisioningRoutes(r, sqlStore, store, d)
	mountSimpleAuthRoutes(r, sqlStore, store, d)
	mountAuthRoutes(r, d)
	mountTrustRoutes(r, d)
	mountOrgAndAdminRoutes(r, cfg, d)
	mountVaultAndSchemaRoutes(r, sqlStore, store, d)
	mountProjectScopedRoutes(r, cfg, sqlStore, store, d)
	mountEmailRoutes(r, d)
	mountMCP(r, cfg, d)

	// Phase 7: /http/* dispatch is mounted BEFORE the bare /{fnId} route so
	// chi's router doesn't treat the literal segment "http" as a function id.
	// A successful invoke is end-user traffic, the strongest "this project is
	// alive" signal the platform sees — so it feeds project_activity too.
	functionsOffered := d.fnHandler.PublicRequireFunctions(cfg.FunctionsAvailable())
	r.With(functionsOffered, custommw.TenantContext, d.activity).HandleFunc("/functions/v1/{projectId}/http/*", d.fnHandler.PublicHttpInvoke)
	r.With(functionsOffered, custommw.TenantContext, d.activity).HandleFunc("/functions/v1/{projectId}/{fnId}", d.fnHandler.PublicInvoke)
	// Internal runtime → provisioning callback for export metadata capture.
	// Authenticates via X-Excalibase-Runtime-Token (shared runtime secret),
	// not JWT — this is server-to-server only.
	r.Post("/internal/runtime/functions/{fnId}/metadata", d.fnHandler.ReceiveExportMetadata)
	// ctx.scheduler from a project's runtime: recorded as the scheduler's
	// login, which alone writes the platform's scheduler tables (EXC-623).
	r.Post("/internal/runtime/projects/{projectId}/scheduler", d.fnHandler.InternalSchedule)
	// Phase 7: server-to-server bridge used by ctx.runQuery/runMutation/
	// runAction to invoke a sibling function. Same shared-secret auth as
	// the metadata callback above.
	r.With(d.activity).Post("/internal/invoke/{projectId}/{fnId}", d.fnHandler.InternalInvoke)
	return r
}

// mountMCP serves MCP for coding tools (ADR 0037). Each tool is an
// in-process request through r itself, so it meets the same gates as Studio.
func mountMCP(r *chi.Mux, cfg config.AppConfig, d *handlerDeps) {
	settings := mcpSettings(cfg)
	settings.Features = d.features
	settings.Confirmations = d.mcpConfirms
	r.With(features.Require(d.features, features.MCP), d.rlAuthed).Handle("/mcp", mcpserver.NewHandler(r, d.mcpAudit, settings))
}

// mountProvisioningRoutes attaches /api/provision and its per-project sub-router.
func mountProvisioningRoutes(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	r.Route("/api/provision", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.Get("/", d.provHandler.ListInstances)
		// A project-bound PAT may not mint new projects.
		r.With(auth.RequireUnboundCredential, custommw.LimitBody(custommw.DefaultBodyLimit)).Post("/", d.provHandler.Provision)
		r.Post("/estimate", d.provHandler.EstimateCost)

		r.Route("/{projectId}", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(d.rlDataPlane)
			r.Use(d.activity)

			// Org-role tiers on top of membership (Owner⊇Admin⊇Developer⊇Viewer):
			//   reads = any member (Viewer); writes = Developer; credentials +
			//   destructive lifecycle = Admin. Platform admins bypass. (RBAC gate)
			owner := custommw.RequireProjectRole(domain.OrgRoleOwner, store, sqlStore)
			admin := custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore)
			dev := custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore)
			// Every route below that works on the project's database answers
			// 409 for a project created without one (EXC-426).
			db := custommw.RequireProjectDatabase(store)

			// Reads — any member.
			r.Get("/", d.provHandler.GetStatus)
			r.With(dev, auth.RequireWriteCapableForSecrets, db).Get(logsRoute, d.provHandler.GetLogs)
			r.With(db).Get("/maintenance-window", d.provHandler.GetMaintenanceWindow)
			r.With(db).Get("/cluster", d.provHandler.GetClusterSettings)

			// Admin — opting out of the weekly updates or moving their window.
			r.With(admin, db).Put("/maintenance-window", d.provHandler.SetMaintenanceWindow)

			// Owner — turning protection off is what makes a project deletable.
			r.With(owner).Patch("/deletion-protection", d.provHandler.SetDeletionProtection)

			// Admin+ — credentials and destructive lifecycle. Pause/resume stop
			// and restart the tenant workload, so they sit with the lifecycle tier.
			r.With(admin).Delete("/", d.provHandler.Delete)
			r.With(owner).Post("/deletion/cancel", d.provHandler.CancelDeletion)
			r.With(auth.RequireWriteCapableForSecrets, admin, db).Get("/credentials", d.provHandler.GetCredentials)
			r.With(admin, db).Post("/credentials/rotate", d.provHandler.RotateCredentials)
			// A DocumentDB project's own Mongo users hand out passwords (EXC-427).
			r.With(admin, db).Route("/documentdb/users", d.provHandler.MongoUserRoutes)
			// Sets an existing DocumentDB project up for realtime; may restart a single host's database once (EXC-929).
			r.With(features.Require(d.features, features.DocumentDBRealtime), admin, db).Post("/documentdb/realtime", d.provHandler.EnableDocumentDBRealtime)
			// The collections the engine serves a DocumentDB project's documents from (EXC-930).
			r.With(features.Require(d.features, features.DocumentDBEngine), admin, db).Route("/documentdb/collections", d.provHandler.DocumentCollectionRoutes)
			r.With(admin).Post("/backups/purge", d.provHandler.PurgeBackups)
			// Pausing stops the database; a project without one has nothing to pause.
			r.With(admin, db).Post("/pause", d.provHandler.Pause)
			r.With(admin, db).Post("/resume", d.provHandler.Resume)
			r.With(admin, db).Post("/upgrade", d.provHandler.UpgradeMinorVersion)
			// Any member reads where a major upgrade stands; Admin+ starts one (EXC-668).
			if d.majorUpgradeHandler != nil {
				r.With(features.Require(d.features, features.MajorUpgrade), db).Route("/major-upgrade", func(r chi.Router) {
					r.Get("/", d.majorUpgradeHandler.Status)
					r.With(admin).Post("/", d.majorUpgradeHandler.Start)
				})
			}
			// Admin+ — resizing, re-tiering and tuning a running database (EXC-492).
			r.With(admin, db).Post("/storage", d.provHandler.ResizeStorage)
			r.With(admin, db).Post("/tier", d.provHandler.ChangeTier)
			// Admin+ — how many copies the database runs, behind dbha or planbudget (EXC-952); the service refuses it while neither charges.
			r.With(features.RequireAny(d.features, features.DBHA, features.PlanBudget), admin, db).Put("/copies", d.provHandler.SetCopies)
			// Admin+ — the read-only login of a project made before it existed; the password is shown once (EXC-955).
			r.With(features.Require(d.features, features.DBHA), admin, db).Post("/read-login", d.provHandler.CreateReaderLogin)
			// Read replicas (EXC-956): any member lists them, Admin+ of the source's org makes one, never a project-bound token; no builder is wired yet, so a create answers 503.
			r.With(features.Require(d.features, features.ReadReplicas), db).Route("/replicas", func(r chi.Router) { d.replicaHandler.Routes(r, auth.RequireUnboundCredential, admin) })
			r.With(admin, db).Put("/parameters", d.provHandler.TuneParameters)
			// Admin+ — adding the database to a project created without one;
			// it creates a cluster the same way creating a project does.
			r.With(admin).Post("/database", d.provHandler.AddDatabase)
			// Admin+ — building the database of a failed, rolled-back project again (EXC-762).
			r.With(features.Require(d.features, features.FailedRetry), admin, db).Post("/retry", d.provHandler.RetryFailed)

			// Read-only subtrees — any member.
			r.With(db).Route("/metrics", func(r chi.Router) { d.metricsHandler.Routes(r) })
			r.With(db).Route("/performance", func(r chi.Router) { d.perfHandler.Routes(r) })
			// Slow queries (EXC-654): reads any member, reset Developer+, and
			// Admin+ turns statistics on, which restarts a Postgres database.
			r.With(features.Require(d.features, features.SlowQueries), db).Route("/slow-queries", func(r chi.Router) {
				r.Get("/", d.queryStatsHandler.List)
				r.With(dev).Post("/reset", d.queryStatsHandler.Reset)
				r.With(admin).Post("/enable", d.queryStatsHandler.Enable)
			})

			// Request charts (EXC-656): any member reads them.
			if d.requestMetricsHandler != nil {
				r.With(features.Require(d.features, features.RequestMetrics), db).Get("/requests", d.requestMetricsHandler.Charts)
			}

			// Developer+ subtrees — schema/data-plane authoring.
			r.Group(func(r chi.Router) {
				r.Use(dev)
				r.Use(db)
				r.Route("/audit", func(r chi.Router) { d.auditHandler.Routes(r, admin) })
				r.Route("/migrations", func(r chi.Router) { d.migrationHandler.Routes(r) })
				r.Route("/permissions", d.permissionHandler.PermissionRoutes)
				r.Route("/tracked-functions", d.permissionHandler.TrackedFunctionRoutes)
				r.Route("/function-permissions", d.permissionHandler.FunctionPermissionRoutes)
				r.With(features.Require(d.features, features.Advisors)).Get("/advisors", d.advisorsHandler.Get)
			})

			// Admin+ — copying the database into a new project (EXC-667). The
			// flag is asked first so the route is unmounted, not forbidden, while off.
			r.With(features.Require(d.features, features.DBCopy), auth.RequireUnboundCredential, admin, db).Post("/backup/copy", d.backupHandler.Copy)

			// Admin+ subtrees — backup/restore and full-DB snapshots (dump +
			// restore are destructive/exfil; kept Admin-only as the safe default).
			r.Group(func(r chi.Router) {
				r.Use(admin)
				r.Use(db)
				r.Route("/backup", func(r chi.Router) { d.backupHandler.Routes(r) })
				r.Route("/snapshot", func(r chi.Router) {
					// The GET export is a whole-database dump: it hands out the data, so a
					// write-less token is refused, and a cookie GET needs a trusted Origin or Referer.
					r.Use(auth.RequireWriteCapableForSecrets, custommw.RequireTrustedOriginForCookieGet(d.trustedOrigins))
					d.snapshotHandler.Routes(r)
				})
			})
		})
	})
}

// mountSimpleAuthRoutes mounts the small auth-gated subtrees (alerts, setup, parameter groups).
func mountSimpleAuthRoutes(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	// Read-only tier specs for any authenticated user (the provision page tier
	// selector). Editing stays admin-only under /api/admin/tiers.
	r.Route("/api/tiers", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.Get("/", d.tierHandler.List)
	})
	// The PostgreSQL image catalogue, read-only, for the create-project form's
	// version picker and its DocumentDB option. It is served rather than
	// duplicated in the client because both the supported set and the
	// DocumentDB rule move when the catalogue moves.
	r.Route("/api/postgres", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		d.pgCatalogHandler.Routes(r)
	})
	// The MySQL versions a project may be created on (ADR 0041), dark until
	// the mysql feature is on.
	r.Route("/api/mysql", func(r chi.Router) {
		r.Use(features.Require(d.features, features.MySQL), auth.RequireAuth)
		handler.NewMySQLCatalogHandler().Routes(r)
	})
	r.Route("/api/alerts", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		d.alertHandler.Routes(r)
		// The per-project read names a tenant: bind it to the caller like every
		// other project route, under the segment where {projectId} exists.
		r.Route("/project/{projectId}", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(projectAccess(store, sqlStore, d)...)
			d.alertHandler.ProjectRoutes(r)
		})
	})
	// /status is unauthenticated (the installer polls it before any credential
	// exists), so RequireAuth sits on the install route inside Routes instead
	// of on the whole subtree, and the per-IP limiter carries the poll.
	r.Route("/api/setup", func(r chi.Router) {
		d.setupHandler.Routes(r, d.rlStatus)
	})
	r.Route("/api/parameter-groups", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.Use(auth.RequireUnrestrictedCredentialForWrites)
		d.pgHandler.Routes(r)
	})
}

// buildStudioOAuthHandlers offers Google and GitHub sign-in for the providers
// whose client id and secret are in the vault at oauth/studio/<provider>, and,
// beside it, builds the GitHub verification of the limited trial (EXC-899). Both use the one GitHub
// callback, so the sign-in handler hands verification callbacks over.
func buildStudioOAuthHandlers(cfg config.AppConfig, vc vaultclient.VaultClient, sqlStore storage.PlatformStore, authHandler *handler.AuthHandler) (*handler.StudioOAuthHandler, *handler.TrustVerifyHandler) {
	signIn := studiooauth.New(studioSignInProviders(), vc, sqlStore, cfg.StudioURL, &http.Client{Timeout: 15 * time.Second})
	signIn.ActivityWindowDays = cfg.Trust.GitHubActivityWindowDays
	oauth := handler.NewStudioOAuthHandler(signIn, authHandler, sqlStore, cfg.StudioURL)
	holder, ok := sqlStore.(interface {
		Verifications(cooldownDays int) trust.VerificationStore
	})
	if !ok {
		return oauth, nil
	}
	verifications := holder.Verifications(cfg.Trust.ClaimCooldownDays)
	wait := time.Duration(cfg.Trust.VerifyRetryMinutes) * time.Minute
	verifier := trust.NewVerifier(cfg.Features(), signIn, verifications, trustPolicy(cfg), wait)
	verify := handler.NewTrustVerifyHandler(verifier, signIn, verifications, trustPolicy(cfg), wait, cfg.StudioURL)
	oauth.SetVerifyCallback(verify.Callback)
	return oauth, verify
}

// mountTrustRoutes serves the verify-with-GitHub card's API. The flag goes
// first, so while it is off these answer as never mounted.
func mountTrustRoutes(r *chi.Mux, d *handlerDeps) {
	if d.trustVerifyHandler == nil {
		return
	}
	r.Route("/api/trust", func(r chi.Router) {
		r.Use(features.Require(d.features, features.LimitedTrial))
		r.Use(auth.RequireAuth)
		r.Use(d.rlTrustVerify)
		r.Use(auth.RequireUnrestrictedCredentialForWrites)
		d.trustVerifyHandler.Routes(r)
	})
}

func studioSignInProviders() []studiooauth.Provider {
	return []studiooauth.Provider{studiooauth.Google(studiooauth.GoogleEndpoints), studiooauth.GitHub(studiooauth.GitHubEndpoints)}
}

// buildSSOProvidersHandler lets platform admins configure the providers in the
// vault path sign-in reads on every request.
func buildSSOProvidersHandler(cfg config.AppConfig, vc vaultclient.VaultClient, audit storage.PlatformStore) *handler.SSOProvidersHandler {
	names := make([]string, 0, 2)
	for _, p := range studioSignInProviders() {
		names = append(names, p.Name)
	}
	if vc == nil {
		return handler.NewSSOProvidersHandler(names, nil, cfg.StudioURL, audit)
	}
	return handler.NewSSOProvidersHandler(names, vc, cfg.StudioURL, audit)
}

// statusReadsPerMinute is the anonymous status reads one network may make per minute: a page load
// makes one or two, and the wizard polls every 5 s, so a shared office address stays under it.
const statusReadsPerMinute = 120

// tokenCreateBudget is how many personal access tokens one user may mint per
// hour. Install scripts mint two; nobody legitimately needs more than a few.
const tokenCreateBudget = 20

// accessKeyFailureBudget is how many failed access-key attempts one network may
// make per minute before further failures answer 429. A valid key is not counted.
const accessKeyFailureBudget = 30

// metricsScrapesPerMinute is a scrape a second for one key holder on one
// project; the data changes once a minute.
const metricsScrapesPerMinute = 60

func newMetricsScrapeLimiter() func(http.Handler) http.Handler {
	return custommw.RateLimit(custommw.PerProjectAndUser, metricsScrapesPerMinute, time.Minute)
}

func newTokenCreateLimiter(counter ratelimit.Counter) func(http.Handler) http.Handler {
	return sharedLimit(counter, "token-create", custommw.PerUser, tokenCreateBudget, time.Hour)
}

// sharedLimit is an abuse limit every replica spends from together. A counter that cannot be
// read refuses the request.
func sharedLimit(counter ratelimit.Counter, scope string, key custommw.KeyFunc, limit int, window time.Duration) func(http.Handler) http.Handler {
	return custommw.SharedRateLimit(key, ratelimit.NewLimiter(counter, scope, limit, window))
}

// orgCreateBudget is how many organization creates one user may attempt per
// hour. An account owns one free org, so a few attempts cover typos and
// taken slugs.
const orgCreateBudget = 10

// trustVerifyBudget is the trust card's requests per user per minute: it reads status on each Home visit and starts one check.
const trustVerifyBudget = 30

func newOrgCreateLimiter(counter ratelimit.Counter) func(http.Handler) http.Handler {
	return sharedLimit(counter, "org-create", custommw.PerUser, orgCreateBudget, time.Hour)
}

// mountAuthRoutes mounts /api/auth (mixed public + authed).
func mountAuthRoutes(r *chi.Mux, d *handlerDeps) {
	r.Route("/api/auth", func(r chi.Router) {
		authBody := custommw.LimitBody(custommw.AuthBodyLimit)
		r.With(d.rlUnauth, authBody).Post("/register", d.authHandler.Register)
		r.With(d.rlUnauth, authBody).Post("/login", d.authHandler.Login)
		r.With(d.rlUnauth, authBody).Post("/login/mfa", d.studioMFAHandler.CompleteLogin)
		r.With(d.rlStatus).Get("/setup-status", d.authHandler.GetSetupStatus)
		r.Route("/oauth", func(r chi.Router) { d.oauthHandler.Routes(r, d.rlUnauth) })
		r.With(d.rlAuthed).Post("/logout", d.authHandler.Logout)
		r.With(auth.RequireAuth, d.rlAuthed).Get("/me", d.authHandler.Me)
		r.With(auth.RequireAuth, auth.RequireSessionCredential, d.rlAuthed).Route("/mfa", func(r chi.Router) {
			r.Get("/", d.studioMFAHandler.Status)
			r.Post("/enroll", d.studioMFAHandler.Enroll)
			r.Post("/enroll/confirm", d.studioMFAHandler.ConfirmEnrollment)
			r.Post("/disable", d.studioMFAHandler.Disable)
		})
		r.With(auth.RequireAuth, d.rlAuthed, auth.RequireUnrestrictedCredentialForWrites).Route("/users", func(r chi.Router) {
			r.With(auth.RequirePermission(auth.PermManageUsers)).Get("/", d.authHandler.ListUsers)
			r.With(auth.RequirePermission(auth.PermManageUsers)).Post("/", d.authHandler.CreateUser)
			r.With(auth.RequirePermission(auth.PermManageUsers)).Delete("/{userId}", d.authHandler.DeleteUser)
			r.With(auth.RequirePermission(auth.PermManageUsers)).Post("/{userId}/verify-email", d.authHandler.MarkEmailVerified)
			r.With(auth.RequirePermission(auth.PermManageUsers), auth.RequireSessionCredential).Post("/{userId}/mfa/reset", d.studioMFAHandler.AdminReset)
		})
		r.With(auth.RequireAuth, d.rlAuthed).Route("/tokens", func(r chi.Router) {
			r.Get("/", d.authHandler.ListTokens)
			r.With(d.rlTokenCreate).Post("/", d.authHandler.CreateToken)
			r.Delete("/{tokenHash}", d.authHandler.RevokeToken)
			r.Post("/{tokenHash}/rotate", d.authHandler.RotateToken)
		})
	})
}

// mountOrgAndAdminRoutes mounts /api/orgs and /api/admin.
func mountOrgAndAdminRoutes(r *chi.Mux, cfg config.AppConfig, d *handlerDeps) {
	creditsGate := mountCredits(d)
	mountPlanBudget(cfg, d)
	mountRetainedBackups(d)
	if d.creditsHandler != nil {
		r.Route("/api/credits", func(r chi.Router) {
			r.Use(auth.RequireAuth)
			r.Use(custommw.LimitBody(custommw.DefaultBodyLimit))
			d.creditsHandler.PersonRoutes(r, creditsGate)
		})
	}
	r.Route("/api/orgs", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		// Membership and org lifecycle widen who holds authority, so a
		// narrowed PAT (project-bound or scope-limited) may only read here.
		r.Use(auth.RequireUnrestrictedCredentialForWrites)
		r.Use(custommw.LimitBody(custommw.DefaultBodyLimit))
		d.orgHandler.Routes(r, cfg.IsCloud(), d.rlOrgCreate)
	})
	mountNotices(r, d)
	r.Route("/api/admin", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		// Service accounts keep their own gates: the bootstrap Job's capability
		// token may create the principals it manages, which the blanket
		// unrestricted-write gate below would refuse before the handler runs.
		r.Route("/service-accounts", func(r chi.Router) { d.svcAcctHandler.Routes(r) })
		// Before the unrestricted-write gate below: that gate answers a narrowed token with a 403, and
		// these routes must not answer anyone but a platform admin's session differently from a missing one.
		mountAdminAudit(r, d)
		r.Route("/analytics", func(r chi.Router) { d.adminAnalyticsHandler.Routes(r) })
		r.Route("/network", func(r chi.Router) { d.adminNetworkHandler.Routes(r) })
		if d.dbIsolationHandler != nil {
			r.Route("/db-isolation", func(r chi.Router) { d.dbIsolationHandler.Routes(r) })
		}
		mountAbuseTriage(r, d)
		r.Group(func(r chi.Router) {
			r.Use(auth.RequireUnrestrictedCredentialForWrites)
			r.Group(func(r chi.Router) { d.adminHandler.Routes(r) })
			r.Group(func(r chi.Router) { d.adminConsoleHandler.Routes(r) })
			r.Route("/attention", func(r chi.Router) { d.adminAttentionHandler.Routes(r) })
			if d.adminSigningKeys != nil {
				r.Route("/signing-key", func(r chi.Router) { d.adminSigningKeys.Routes(r) })
			}
			if d.adminBehaviourHandler != nil {
				r.Route("/behaviour", func(r chi.Router) { d.adminBehaviourHandler.Routes(r) })
			}
			if d.tenantsAdminHandler != nil {
				r.Route("/tenant-containers", func(r chi.Router) { d.tenantsAdminHandler.Routes(r) })
			}
			r.Group(func(r chi.Router) { d.orgHandler.ConsoleRoutes(r) })
			r.Route("/tiers", func(r chi.Router) {
				r.Use(auth.RequirePermission(auth.PermViewAny))
				d.tierHandler.Routes(r)
			})
			r.With(auth.RequirePermission(auth.PermViewAny)).Get("/storage", d.storageBudgetH.Report)
			mountHostMonitoring(r, d)
			// Studio sign-in providers: the OAuth client decides who can sign in,
			// so only an unnarrowed platform-admin credential may change it.
			r.Route("/sso-providers", func(r chi.Router) {
				r.Use(auth.RequirePermission(auth.PermManageUsers))
				d.ssoHandler.Routes(r)
			})
		})
	})
}

// mountAbuseTriage mounts the triage agent's four routes. They take a service token that holds the
// triage capabilities and refuse every session and every other token, so they sit before the
// unrestricted-write gate, which would answer the agent's POSTs with a 403 of its own.
func mountAbuseTriage(r chi.Router, d *handlerDeps) {
	if d.abuseTriageHandler == nil {
		return
	}
	r.Route("/triage", func(r chi.Router) {
		d.abuseTriageHandler.Routes(r, custommw.RequireCapability(custommw.TriageReadCapability()), custommw.RequireCapability(custommw.TriageWriteCapability()))
	})
}

// mountVaultAndSchemaRoutes mounts the optional vault routes and /api/schema.
// The schema surface is project-scoped: {projectId} is bound at the mount so
// RequireProjectAccess runs with it in scope (EXC-349). Binding the guard one
// level higher — before {projectId} exists — would make it a silent no-op and
// let any authenticated studio user read/modify any tenant's database.
func mountVaultAndSchemaRoutes(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	if d.vaultHandler != nil {
		r.Route("/api/vault", func(r chi.Router) { d.vaultHandler.Routes(r) })
	}
	r.Route("/api/schema/{projectId}", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.Use(custommw.TenantContext)
		r.Use(projectAccess(store, sqlStore, d)...)
		// Viewers may browse (GET); DDL / /query / row writes require Developer+ (RBAC gate).
		r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleDeveloper, store, sqlStore))
		r.Use(custommw.RequireProjectDatabase(store))
		// A SQL check runs nothing: it announces no schema change and is no project activity.
		r.With(custommw.LimitBody(custommw.SchemaBodyLimit), d.schemaHandler.RequireValidSchema).Post("/check", d.schemaHandler.CheckSQL)
		r.With(custommw.LimitBody(custommw.SchemaBodyLimit), d.schemaHandler.RequireValidSchema).Post("/api-impact", d.schemaHandler.APIImpact)
		r.Group(func(r chi.Router) {
			r.Use(d.activity)
			mountBackfills(r, d.backfillHandler, d.features, store, sqlStore)
			mountSchemaRoutes(r, sqlStore, store, d)
		})
	})
}

func mountSchemaRoutes(r chi.Router, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	// A preview writes nothing, so it announces no schema change.
	r.Post("/import/preview", d.tableImportHandler.Preview)
	// Read-only SQL is a GET, so a read-only token reaches it, but only on
	// the rung that may run SQL at all.
	// It serves MCP's run_sql, so it is dark with MCP (EXC-554).
	r.With(features.Require(d.features, features.MCP), custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore)).
		Get("/query", d.schemaHandler.ExecuteReadOnlyQuery)
	r.Group(func(r chi.Router) {
		// An oversized body is refused before anything is announced.
		r.Use(custommw.LimitBody(custommw.SchemaBodyLimit))
		r.Use(d.schemaHandler.AnnounceSchemaChange)
		d.schemaHandler.RoutesInner(r)
	})
	r.Group(func(r chi.Router) {
		// The import keeps its own, larger upload limit.
		r.Use(d.schemaHandler.AnnounceSchemaChange)
		r.Post("/import", d.tableImportHandler.Import)
	})
}

// buildSDKKeyManager reaches excalibase-auth with a key-admin token signed by
// the platform key in vault. Without an auth URL or a vault the SDK key
// routes answer 503.
func buildSDKKeyManager(cfg config.AppConfig, vc vaultclient.VaultClient) handler.SDKKeyManager {
	if cfg.AuthInternalURL == "" || vc == nil {
		log.Println("WARN: AUTH_INTERNAL_URL or vault not set — SDK key management is unavailable")
		return nil
	}
	return sdkkeys.NewClient(cfg.AuthInternalURL, sdkkeys.NewSigner(vc), &http.Client{Timeout: 15 * time.Second})
}

// buildEndUserManager reaches excalibase-auth with a user-admin token naming
// the Studio user. Without an auth URL or a vault the end-user routes answer 503.
func buildEndUserManager(cfg config.AppConfig, vc vaultclient.VaultClient) handler.EndUserManager {
	if cfg.AuthInternalURL == "" || vc == nil {
		log.Println("WARN: AUTH_INTERNAL_URL or vault not set — end-user role management is unavailable")
		return nil
	}
	return endusers.NewClient(cfg.AuthInternalURL, sdkkeys.NewSigner(vc), &http.Client{Timeout: 15 * time.Second})
}

// mountProjectScopedRoutes mounts every /api/projects/{projectId}/* subtree.
func mountProjectScopedRoutes(r *chi.Mux, cfg config.AppConfig, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	r.Route("/api/projects/{projectId}/functions", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(handler.RefuseWorkloadsOnReplica(d.containerReplicas))
		r.Use(custommw.RequireFunctions(cfg.FunctionsAvailable()))
		r.Use(d.activity)
		// Edge functions are a tenant-developer feature (author + deploy via
		// Studio), so gate on ORG role, not platform perms — a normal developer
		// holds no platform perm and was previously locked out. Reads = any
		// member; deploy / secrets / invoke = Developer+. (End-users run
		// functions via the public /functions/v1 path, not here.)
		dev := custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore)
		r.Get("/", d.fnHandler.List)
		r.Get("/_metadata", d.fnHandler.ListExportMetadata)
		r.Get("/runtime/status", d.fnHandler.RuntimeStatus)
		r.With(dev).Post("/", d.fnHandler.Create)
		// Function secrets can hold API keys — Developer+ to read or write.
		r.With(dev).Get("/secrets", d.fnHandler.ListSecrets)
		r.With(dev, custommw.LimitBody(custommw.DefaultBodyLimit)).Post("/secrets", d.fnHandler.SetSecret)
		r.With(dev).Delete("/secrets/{key}", d.fnHandler.DeleteSecret)
		// Outbound allowlist: it changes what deployed code can reach, so it
		// carries the same Developer+ gate as a deploy (EXC-348).
		r.With(dev).Get("/egress", d.fnHandler.GetEgress)
		r.With(dev).Put("/egress", d.fnHandler.PutEgress)
		r.Route("/{fnId}", func(r chi.Router) {
			r.Get("/", d.fnHandler.Get)
			r.With(dev).Delete("/", d.fnHandler.Delete)
			r.With(dev).Post("/invoke", d.fnHandler.Invoke)
			r.With(dev, auth.RequireWriteCapableForSecrets).Get(logsRoute, d.fnHandler.Logs)
		})
	})
	// Customer applications (EXC-378): unmounted, so 404, until the hosting
	// epic (EXC-377) is done. Reads = any member; writes = Developer+.
	if cfg.AppHostingEnabled {
		r.Route("/api/projects/{projectId}/apps", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(d.activity)
			r.Use(handler.RefuseWorkloadsOnReplica(d.containerReplicas))
			dev := custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore)
			r.Get("/", d.appHandler.List)
			r.With(dev).Post("/", d.appHandler.Create)
			r.Route("/{appId}", func(r chi.Router) {
				// A pull request preview's own app is the platform's: no route under here reaches it (EXC-660).
				r.Use(d.appHandler.HidePreviewApps())
				r.Get("/", d.appHandler.Get)
				r.With(dev).Patch("/", d.appHandler.Update)
				r.With(dev).Delete("/", d.appDeployHandler.Delete)
				r.With(dev).Post("/pause", d.appDeployHandler.Pause)
				r.With(dev).Post("/resume", d.appDeployHandler.Resume)
				r.With(dev).Post("/disk", d.appDeployHandler.ResizeDisk)
				r.With(dev).Get("/disk", d.appDeployHandler.DiskStatus)
				r.With(dev).Post("/deploy", d.appDeployHandler.Deploy)
				r.Get("/deploys", d.appDeployHandler.ListDeploys)
				// What CI polls (EXC-543), dark with the pipeline.
				r.With(features.Require(d.features, features.Pipeline)).Get("/deploys/{deployId}", d.appDeployHandler.GetDeploy)
				r.With(dev, auth.RequireWriteCapableForSecrets).Get(logsRoute, d.appLogHandler.Logs)
				mountDeployRollbackRoutes(r, sqlStore, d, dev)
				r.With(dev).Put("/secrets/{name}", d.appSecretHandler.Set)
				// Git builds of apps (EXC-547): dark with appgitbuilds, but a connection can always be removed.
				d.siteBuilds.apps.Routes(r, dev, features.Require(d.features, features.AppGitBuilds))
				// Previews of apps (EXC-660) ship dark behind apppreviews, which needs appgitbuilds too.
				d.siteBuilds.apps.PreviewRoutes(r, dev, custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore),
					features.Require(d.features, features.AppPreviews))
				if d.appDomainHandler != nil {
					r.Get("/certificate", d.appDomainHandler.HostCertificate)
					r.Route("/domains", func(r chi.Router) {
						r.Get("/", d.appDomainHandler.List)
						r.With(dev).Post("/", d.appDomainHandler.Add)
						r.With(dev).Post("/{domainId}/verify", d.appDomainHandler.Verify)
						r.With(dev).Delete("/{domainId}", d.appDomainHandler.Remove)
					})
				}
			})
		})
		// Private network between the project's apps (EXC-524): any member
		// reads it; opening app-to-app traffic is an admin decision.
		if d.appNetworkHandler != nil {
			r.Route("/api/projects/{projectId}/app-network", func(r chi.Router) {
				r.Use(custommw.TenantContext)
				r.Use(auth.RequireAuth)
				r.Use(projectAccess(store, sqlStore, d)...)
				r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleAdmin, store, sqlStore))
				r.Use(d.activity)
				d.appNetworkHandler.Routes(r)
			})
		}
		// Templates (EXC-526): any member reads them; deploy is Developer+, and
		// the handler asks for Admin+ when the deploy opens the private network.
		r.Route("/api/projects/{projectId}/app-templates", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(d.activity)
			r.Use(handler.RefuseWorkloadsOnReplica(d.containerReplicas))
			d.appTemplateHandler.ReadRoutes(r)
			r.With(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore)).
				Post("/{templateId}/deploy", d.appTemplateHandler.Deploy)
		})
		r.Route("/api/projects/{projectId}/registry-credentials", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(d.activity)
			dev := custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore)
			r.Get("/", d.registryCredHandler.List)
			r.With(dev).Put("/{registry}", d.registryCredHandler.Set)
			r.With(dev).Delete("/{registry}", d.registryCredHandler.Remove)
		})
	}
	// Sites (EXC-353): mounted on every install so callers learn it is not
	// available here; reads = any member, writes = Developer+.
	r.Route("/api/projects/{projectId}/sites", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(d.activity)
		r.Use(handler.RefuseWorkloadsOnReplica(d.containerReplicas))
		d.siteHandler.Routes(r, custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		d.siteBuilds.handler.Routes(r, custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		// Previews (EXC-660) ship dark behind sitepreviews.
		d.siteBuilds.handler.PreviewRoutes(r.With(features.Require(d.features, features.SitePreviews)),
			custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore), custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
	})
	// The git host's webhook and sign-in callback (EXC-354): a signature or a single-use state is the credential.
	r.With(siteGitWebhookRate).Route("/api/sites/github", d.siteBuilds.handler.PublicRoutes)
	r.Route("/api/projects/{projectId}/schema", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(d.activity)
		r.With(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore), custommw.RequireProjectDatabase(store)).Post("/apply", d.fnHandler.ApplySchemaFromStore)
	})
	// What the caller may do on the project, for tools that confirm before a delete (EXC-824).
	r.Route("/api/projects/{projectId}/access", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Get("/", handler.ProjectRightsHandler{}.Get)
	})
	r.Route("/api/projects/{projectId}/info", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(d.activity)
		r.Get("/", d.provHandler.GetProjectInfo)
	})
	// Browser-origin allowlist (EXC-23): it decides which web apps may call
	// the project's data plane, so reads and writes carry the same Developer+
	// gate as the other data-plane authoring surfaces.
	// SDK api keys (EXC-10): any member sees prefixes; a publishable key is
	// Developer+, a secret (service-role) key is Admin. The browser never holds the credential auth
	// is called with.
	r.Route("/api/projects/{projectId}/sdk-keys", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleDeveloper, store, sqlStore))
		d.sdkKeysHandler.Routes(r) // a secret (service-role) key is Admin-only, checked in Create
	})
	mountMetricsEndpoint(r, sqlStore, store, d)
	mountProjectContainers(r, sqlStore, store, d)
	mountContainerProjects(r, sqlStore, store, d)
	mountLogDrains(r, sqlStore, store, d)
	mountDBReadAddress(r, sqlStore, store, d)
	mountRegistryToken(r, d)
	mountInternalRegistry(r, sqlStore, store, d)
	mountAuthProviders(r, sqlStore, store, d)
	mountAuthHooks(r, sqlStore, store, d)
	// What AI coding tools did in the project through MCP (EXC-544).
	r.Route("/api/projects/{projectId}/ai-activity", func(r chi.Router) {
		r.Use(features.Require(d.features, features.MCP))
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		d.aiActivityHandler.Routes(r)
	})
	// End users and their roles (EXC-370): who a project's app users run as
	// is a project admin's decision, and every change is audited.
	r.Route("/api/projects/{projectId}/end-users", func(r chi.Router) {
		endUserAdmin := func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
			r.Use(d.activity)
		}
		r.Group(func(r chi.Router) {
			endUserAdmin(r)
			d.endUsersHandler.Routes(r)
		})
		// One user's details, metadata and deletion (EXC-662); the flag goes
		// first so that while it is off these answer as never mounted.
		r.Group(func(r chi.Router) {
			r.Use(features.Require(d.features, features.AuthUser))
			endUserAdmin(r)
			d.endUsersHandler.AccountRoutes(r)
		})
		// An end user's MFA reset (EXC-662), unmounted while authmfa is off.
		r.Group(func(r chi.Router) {
			r.Use(features.Require(d.features, features.AuthMFA))
			endUserAdmin(r)
			d.endUsersHandler.FactorRoutes(r)
		})
	})
	r.Route("/api/projects/{projectId}/cors", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		r.Use(d.activity)
		r.Get("/", d.provHandler.GetCors)
		r.Put("/", d.provHandler.PutCors)
		r.Post("/origins", d.provHandler.AddCorsOrigin)
		r.Delete("/origins", d.provHandler.RemoveCorsOrigin)
	})
	// Public database endpoint (EXC-410): reads report the host, port and
	// cluster CA a client needs to connect and verify, so Developer+ can
	// see them; opening the database to the internet is an admin decision,
	// so writes carry the Admin gate.
	r.Route("/api/projects/{projectId}/db-endpoint", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		endpointWrites := []func(http.Handler) http.Handler{
			custommw.RequireProjectRoleForWrites(domain.OrgRoleAdmin, store, sqlStore),
			custommw.RequireProjectDatabase(store),
			d.activity,
		}
		r.With(endpointWrites...).Get("/", d.provHandler.GetDBEndpoint)
		r.With(endpointWrites...).Put("/", d.provHandler.PutDBEndpoint)
		// Who may reach the public port (EXC-665); unmounted while dballowlist is off.
		r.With(append([]func(http.Handler) http.Handler{features.Require(d.features, features.DBAllowList)}, endpointWrites...)...).
			Route("/allowed-sources", d.allowListRoutes())
		// Blocked addresses (EXC-923); unmounted while dbguard is off.
		r.With(append([]func(http.Handler) http.Handler{features.Require(d.features, features.DBGuard)}, endpointWrites...)...).
			Route("/bans", d.bansRoutes())
	})
	// Auth settings (EXC-367): requireEmailVerification + siteUrl feed the
	// auth service's signup/redirect behavior, so reads and writes carry the
	// same Developer+ gate as the other data-plane authoring surfaces.
	r.Route("/api/projects/{projectId}/auth-settings", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
			// With end-user sign-in on, these settings decide where sign-in codes go (EXC-662).
			r.Use(features.WhenAnyOn(d.features, []features.Feature{features.AuthOAuth, features.AuthOTP, features.AuthGuest},
				custommw.RequireProjectRoleForWrites(domain.OrgRoleAdmin, store, sqlStore)))
			r.Use(d.activity)
			r.Get("/", d.provHandler.GetAuthSettings)
			r.Put("/", d.provHandler.PutAuthSettings)
		})
		// The guest Turnstile secret (EXC-662): Admin-only, written to the vault;
		// the flag goes first so that while it is off these answer as never mounted.
		r.Group(func(r chi.Router) {
			r.Use(features.Require(d.features, features.AuthGuest))
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
			r.Use(d.activity)
			r.Put("/guest-captcha", d.provHandler.PutGuestCaptcha)
			r.Delete("/guest-captcha", d.provHandler.DeleteGuestCaptcha)
		})
		// The end-user MFA switch (EXC-662): Admin-only, as the switch decides
		// whether enrolled factors are asked for at all.
		r.Group(func(r chi.Router) {
			r.Use(features.Require(d.features, features.AuthMFA))
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
			r.Use(d.activity)
			r.Put("/mfa", d.provHandler.PutAuthMFA)
		})
	})
	r.Route("/api/projects/{projectId}/realtime", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		// Listing the published tables is a read any member may make; enabling
		// or disabling one alters the database publication, so it sits on the
		// same Developer+ rung as every other data-plane authoring surface. The
		// mount enforced membership and nothing else, which let a Viewer call
		// /disable-all (EXC-395).
		r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleDeveloper, store, sqlStore))
		r.Use(custommw.RequireProjectDatabase(store))
		r.Use(d.activity)
		d.realtimeHandler.Routes(r)
	})
	// Studio's DocumentDB document browser: reading collections, documents
	// and indexes is open to any member; every write is Developer+, the rung
	// the rest of the data plane uses.
	if d.documentsHandler != nil {
		r.Route("/api/projects/{projectId}/documentdb", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleDeveloper, store, sqlStore))
			r.Use(custommw.RequireProjectDatabase(store))
			r.Use(d.activity)
			d.documentsHandler.Routes(r)
		})
	}
	if d.storageHandler != nil {
		r.Route("/api/projects/{projectId}/storage", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			// Listing buckets and objects and minting a download URL are reads
			// any member may make; creating or dropping a bucket, uploading,
			// confirming and deleting objects change what the project stores,
			// so they carry the Developer+ gate the rest of the data plane
			// does. The mount enforced membership and nothing else, which let a
			// Viewer delete a bucket and everything in it (EXC-395).
			r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleDeveloper, store, sqlStore))
			r.Use(d.activity)
			d.storageHandler.Routes(r)
			r.With(features.Require(d.features, features.AppStorage)).Put("/buckets/{bucket}/access", d.storageHandler.UpdateBucketAccess)
			if d.s3KeysHandler != nil {
				// An S3 key is a credential: minting or revoking one is Admin
				// work, as it is for every other project credential.
				r.With(features.Require(d.features, features.S3),
					handler.RequireCredentialPermission(handler.PermCreateAccessKey)).Group(d.s3KeysHandler.Routes)
			}
		})
		mountAppStorage(r, sqlStore, store, d)
		// The public object path is anonymous, so it sits outside the
		// project-access gate and carries the rule itself: no downloads are
		// signed for a project the platform must not serve (EXC-401).
		r.Group(func(r chi.Router) {
			r.Use(custommw.RequireServableProject(store, d.orgGuard))
			d.storageHandler.PublicRoutes(r)
		})
		// Phase 10: ctx.storage runtime-to-provisioning routes. Auth via
		// X-Excalibase-Runtime-Token shared secret — same secret the
		// Deno runtime uses for /deploy and /internal/invoke. Mounted
		// on the root router because internal callers don't have a
		// user JWT and don't ride the project-access middleware.
		d.storageHandler.InternalRoutes(r)
	}
}

// mountMetricsEndpoint serves a project's metrics to its own Prometheus,
// Grafana or Datadog (EXC-657): any member or the project's metrics key reads
// it; only Admins make and revoke keys. Scrapes do not count as project activity.
func mountMetricsEndpoint(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	if d.metricsEndpointHandler != nil {
		r.Route("/api/projects/{projectId}/metrics", func(r chi.Router) {
			r.Use(features.Require(d.features, features.MetricsEndpoint))
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(d.rlMetricsScrape)
			r.Get("/", d.metricsEndpointHandler.Serve)
		})
	}
	if d.metricsKeysHandler != nil {
		r.Route("/api/projects/{projectId}/metrics-keys", func(r chi.Router) {
			r.Use(features.Require(d.features, features.MetricsEndpoint))
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
			d.metricsKeysHandler.Routes(d.rlTokenCreate)(r)
		})
	}
}

// mountLogDrains serves a project's log forwarding (EXC-658): only Admins
// see or change drains. The forwarder pod pulls batches with its own token.
func mountLogDrains(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	if d.logDrainsHandler != nil {
		r.Route("/api/projects/{projectId}/log-drains", func(r chi.Router) {
			r.Use(features.Require(d.features, features.LogDrains))
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
			r.Use(d.rlAuthed)
			d.logDrainsHandler.Routes(r)
		})
	}
	if d.logForwarderHandler != nil {
		r.Group(func(r chi.Router) {
			r.Use(features.Require(d.features, features.LogDrains))
			d.logForwarderHandler.Mount(r, custommw.RequireInternalListener)
		})
	}
}

// mountAuthProviders serves a project's end-user sign-in providers (EXC-662):
// any Developer reads them; a write carries the client secret, so it is an
// Admin's (ADR 0022).
func mountAuthProviders(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	r.Route("/api/projects/{projectId}/auth-providers", func(r chi.Router) {
		r.Use(features.Require(d.features, features.AuthOAuth))
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleAdmin, store, sqlStore))
		r.Use(d.activity)
		r.Get("/", d.provHandler.GetAuthProviders)
		r.Put("/{provider}", d.provHandler.PutAuthProvider)
		r.Delete("/{provider}", d.provHandler.DeleteAuthProvider)
	})
}

// mountAuthHooks serves the end-user auth hooks settings (EXC-662): Developer
// reads (host only; an Admin gets each full URL, so no read-only token), Admin
// writes; the flag goes first so that while it is off these answer as never mounted.
func mountAuthHooks(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	r.Route("/api/projects/{projectId}/auth-hooks", func(r chi.Router) {
		r.Use(features.Require(d.features, features.AuthHooks))
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleAdmin, store, sqlStore))
		r.Use(d.activity)
		r.With(auth.RequireWriteCapableForSecrets).Get("/", d.provHandler.GetAuthHooks)
		r.Post("/secret", d.provHandler.RotateAuthHookSecret)
		r.Delete("/secret", d.provHandler.DeleteAuthHookSecret)
		r.Put("/{hook}", d.provHandler.PutAuthHook)
	})
}

// mountAppStorage serves a project's buckets to its app users (EXC-560): a
// project JWT, the bucket's access rule for its role, and CORS from the
// project's own allowlist.
func mountAppStorage(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	if d.fnHandler == nil {
		return
	}
	cors, _ := sqlStore.(storage.ProjectCorsStore)
	endUsers := handler.NewEndUserStorageHandler(d.storageHandler, d.fnHandler, cors)
	r.Route("/storage/v1/{projectId}", func(r chi.Router) {
		r.Use(features.Require(d.features, features.AppStorage))
		r.Use(custommw.TenantContext)
		r.Use(custommw.RequireServableProject(store, d.orgGuard))
		r.Use(d.activity)
		endUsers.Routes(r)
	})
}

// mountEmailRoutes mounts /api/email (verify + reset flows) plus the
// /internal/email/send relay used by excalibase-auth.
func mountEmailRoutes(r *chi.Mux, d *handlerDeps) {
	r.Route("/api/email", func(r chi.Router) {
		// The send is keyed per user, not per project: it mails the caller's
		// own address and names no project to key on.
		d.emailTokensHandler.Routes(r, d.rlMailSend)
	})
	if d.internalEmail == nil {
		return
	}
	// The relay is a service-only route: RequireAuth answers 401 without a
	// valid token, and RequireCapability refuses everything that is not a
	// service token granting email:send — a studio session or an ordinary
	// PAT included, since neither carries a permission list.
	r.Group(func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.Use(custommw.RequireCapability(custommw.EmailRelayCapability()))
		d.internalEmail.Routes(r)
	})
}

// newListeners serves one router twice. The public listener is the edge's:
// it believes X-Forwarded-For from TrustedProxyCIDRs. The internal one is for
// in-cluster callers and keys on the TCP peer alone.
func newListeners(cfg config.AppConfig, router http.Handler) (public, internal *http.Server) {
	public = &http.Server{
		Addr:              ":" + cfg.PublicPort,
		Handler:           clientaddr.Middleware(cfg.TrustedProxyCIDRs)(router),
		ReadHeaderTimeout: 30 * time.Second,
	}
	internal = &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           clientaddr.Middleware(nil)(custommw.MarkInternalListener(router)),
		ReadHeaderTimeout: 30 * time.Second,
	}
	return public, internal
}

// releaseDeployClaims is what a stopping replica does with the deploys it watches.
func releaseDeployClaims(deploys *service.AppDeployService) func() {
	if deploys == nil {
		return func() { /* no app hosting here: no claims to give up */ }
	}
	return deploys.ReleaseClaims
}

// startServer serves both listeners until SIGTERM or interrupt, then drains:
// /readyz fails first, then each listener finishes its in-flight requests (up
// to cfg.ShutdownTimeout). It returns after a clean stop so runServer's
// deferred stops run; a listener that breaks on its own exits the process.
func startServer(cfg config.AppConfig, r *chi.Mux, ready *readiness.Checker, streams *streamGate, deploys *service.AppDeployService) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	public, internal := newListeners(cfg, r)
	servers, err := openListeners(public, internal)
	if err != nil {
		log.Fatalf("Server failed: %v", err)
	}
	log.Printf("Excalibase Go server starting: public (edge) on %s, internal on %s", public.Addr, internal.Addr)
	plan := shutdownPlan{Grace: cfg.ShutdownTimeout, DrainDelay: cfg.ShutdownDrainDelay, Drain: ready.Drain, EndStreams: streams.End, Release: releaseDeployClaims(deploys)}
	if err := serveUntilStopped(ctx, servers, plan); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
	log.Printf("Excalibase Go server stopped")
}

// buildPlatformStore opens the PostgreSQL platform store. The platform is
// Postgres-only (self-hosted runs the same CNPG platform-db as cloud), so
// PLATFORM_DB_URL is always required.
func buildPlatformStore(cfg config.AppConfig) storage.PlatformStore {
	if cfg.PlatformDBURL == "" {
		log.Fatal("PLATFORM_DB_URL (PostgreSQL connection string) is required")
	}
	pgStore, err := pgstore.Open(cfg.PlatformDBURL, cfg.PlatformDBMaxConns, cfg.MigrationsAtBoot)
	if err != nil {
		log.Fatalf("Failed to init Postgres platform store: %v", err)
	}
	if err := checkConnectionBudget(context.Background(), pgStore.DB(), cfg.PlatformDBMaxConns, cfg.ProvisioningReplicas); err != nil {
		_ = pgStore.Close()
		log.Fatalf("Platform database connections: %v", err)
	}
	if err := metrics.RegisterPoolStats(pgStore.DB(), "platform"); err != nil {
		log.Printf("platform pool metrics: %v", err)
	}
	log.Println("Using PostgreSQL platform store")
	return pgStore
}

// buildVault selects the vault backend (remote HTTP, or in-process Shamir on
// the Postgres platform store) and returns the client, the local instance (nil
// for HTTP), the KMS client that wraps its unseal share (nil unless awskms),
// and a cleanup function that closes the local vault if any.
func buildVault(cfg config.AppConfig, sqlStore storage.PlatformStore) (vaultclient.VaultClient, *vault.Vault, kmsseal.Encrypter, func()) {
	if cfg.VaultURL != "" {
		log.Printf("Using remote vault at %s", cfg.VaultURL)
		return vaultclient.NewHTTPClient(cfg.VaultURL, cfg.VaultPAT), nil, nil, func() {
			// no-op cleanup: remote HTTP vault has no local handle to close.
		}
	}
	platformStore, ok := sqlStore.(*pgstore.Store)
	if !ok {
		log.Fatal("vault requires the Postgres platform store")
	}
	autoReady := localVaultNeedsAutoReady(cfg)
	localVault, err := newLocalVault(
		vault.NewPostgresStore(platformStore.DB()),
		autoReady,
		cfg.StoragePath+"/unseal.key",
		os.Getenv("VAULT_UNSEAL_KEY"),
	)
	if err != nil {
		log.Fatalf("Failed to init vault (postgres): %v", err)
	}
	log.Printf("Using PostgreSQL vault store (auto-init/unseal at boot: %v)", autoReady)
	if cfg.VaultUnseal.Manual() {
		log.Printf("Vault unseal is manual: the vault stays sealed until a platform admin unseals it in Studio (/setup) or with `excalibase-provisioning vault unseal` in the provisioning container")
	}
	var unsealKMS kmsseal.Encrypter
	if cfg.VaultUnseal.UsesKMS() {
		unsealKMS = unsealWithKMS(localVault, cfg.VaultUnseal)
	}
	return localVault, localVault, unsealKMS, func() { localVault.Close() }
}

// unsealWithKMS opens the vault from its KMS-wrapped unseal key and stops the
// process when it cannot: provisioning never serves with a sealed vault it was
// told how to open (EXC-485).
func unsealWithKMS(localVault *vault.Vault, unseal config.VaultUnseal) *kmsseal.Client {
	ctx := context.Background()
	client, err := kmsseal.NewClient(ctx)
	if err != nil {
		log.Fatalf("vault unseal: KMS client: %v", err)
	}
	if err := kmsseal.UnsealAtBoot(ctx, localVault, client, unseal.Ciphertext); err != nil {
		log.Fatalf("vault unseal: %v", err)
	}
	switch {
	case !localVault.Initialized() && unseal.Ciphertext != "":
		log.Printf("WARN: VAULT_UNSEAL_KEY_CIPHERTEXT is set but the vault is not initialized; the bootstrap Job will initialize it and replace the ciphertext")
	case !localVault.Initialized():
		log.Printf("Vault not initialized yet; unseal key will be kept under KMS")
	default:
		log.Printf("Vault unsealed from its KMS-wrapped unseal key")
	}
	return client
}

// setUpFirstAdminToken fails the start when the one-time first-admin token
// cannot be set up; see establishFirstAdminSetupToken.
func setUpFirstAdminToken(cfg config.AppConfig, sqlStore storage.PlatformStore) {
	err := establishFirstAdminSetupToken(context.Background(), cfg, sqlStore, os.Getenv("SETUP_TOKEN"), log.Printf)
	if err != nil {
		log.Fatalf("Failed to bootstrap first-admin setup token: %v", err)
	}
}

// adoptBootstrapServiceToken gives svc-bootstrap the token the chart generated
// into a Secret (BOOTSTRAP_SERVICE_TOKEN), so the bootstrap Job and the
// token-rotation CronJob never need the platform admin's password (EXC-485).
func adoptBootstrapServiceToken(cfg config.AppConfig, sqlStore storage.PlatformStore) {
	err := auth.AdoptBootstrapServiceToken(context.Background(), sqlStore, sqlStore,
		os.Getenv("BOOTSTRAP_SERVICE_TOKEN"), cfg.BootstrapServicePermissions)
	if err != nil {
		log.Fatalf("Failed to adopt the bootstrap service token: %v", err)
	}
}

// bootstrapDefaultOrgIfNeeded creates the default org for self-hosted mode
// once at least one user exists. Cloud mode skips this — orgs are minted via
// the org API.
func bootstrapDefaultOrgIfNeeded(cfg config.AppConfig, sqlStore storage.PlatformStore) {
	if cfg.IsCloud() {
		return
	}
	all, _ := sqlStore.FindAllUsers(context.Background())
	users := domain.HumanUsers(all)
	if len(users) == 0 {
		return
	}
	if err := auth.BootstrapDefaultOrg(context.Background(), sqlStore, users[0].ID); err != nil {
		log.Fatalf("Failed to bootstrap default org: %v", err)
	}
}

// buildK8sClient wires the K8s client honouring the resolution order
// documented in k8s.NewClientWith.
func buildK8sClient(cfg config.AppConfig) k8s.KubeClient {
	k8sOpts := k8s.ClientOptions{
		KubeconfigPath:        cfg.KubeconfigPath,
		APIURL:                cfg.KubeAPIURL,
		BearerToken:           cfg.KubeBearerToken,
		InsecureSkipTLSVerify: cfg.KubeInsecureSkipVerify,
	}
	if cfg.KubeCACert != "" {
		k8sOpts.CACertPEM = []byte(cfg.KubeCACert)
	}
	k8sClient, err := k8s.NewClientWith(k8sOpts)
	if err != nil {
		// Docker provisioner needs no Kubernetes. Degrade gracefully so the
		// platform boots; k8s-only features (CNPG backup, k8s metrics) are
		// simply unavailable in docker mode.
		if cfg.ProvisionerMode == "docker" {
			log.Printf("WARN: no K8s client (docker mode) — k8s-only features disabled: %v", err)
			return nil
		}
		log.Fatalf("Failed to init K8s client: %v", err)
	}
	configured := k8sClient.WithProjectAccess(k8s.ProjectAccess{
		ClusterRole:    cfg.ProjectNamespaceRole,
		ServiceAccount: cfg.ProvisioningServiceAccount,
		Namespace:      cfg.PodNamespace,
	}).WithMySQL(cfg.MySQLInstalled())
	startProjectAccessBackfill(configured, cfg.ProjectNamespaceRole, log.Printf)
	return configured
}

// projectAccessBackfiller is the client's side of the boot backfill.
type projectAccessBackfiller interface {
	ArmProjectAccessGate()
	BackfillProjectAccess(ctx context.Context) (k8s.BackfillReport, error)
	RetryListProjectNamespaces(ctx context.Context, backoff k8s.Backoff) ([]string, error)
	RetryProjectAccess(ctx context.Context, namespaces []string, backoff k8s.Backoff) []error
}

// startProjectAccessBackfill binds provisioning in project namespaces that
// predate the tenant role, in the background. Boot must not wait for it: with
// 149 namespaces it outlasted the liveness probe. Until a namespace is bound,
// requests into it wait (see k8s accessGate). A failure is logged, not fatal:
// the platform still runs and the namespaces it could bind work.
func startProjectAccessBackfill(client projectAccessBackfiller, role string, logf func(string, ...any)) {
	if role == "" {
		return
	}
	client.ArmProjectAccessGate()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), projectAccessBackfillBudget)
		defer cancel()
		report, err := client.BackfillProjectAccess(ctx)
		logf("project namespace access backfill: %d bound, %d failed in %s", report.Bound, report.Failed, report.Duration.Round(time.Millisecond))
		if err != nil {
			logf("WARN: project namespace access backfill: %v", err)
		}
		retryProjectAccess(client, report, logf)
	}()
}

// retryProjectAccess keeps binding what the backfill could not, for as long as
// the process runs: an unbound namespace makes the storage budget refuse every
// reservation until it is bound. A boot whose list failed binds nothing, so the
// list is retried first. A configuration error is not retried: waiting does not fix it.
func retryProjectAccess(client projectAccessBackfiller, report k8s.BackfillReport, logf func(string, ...any)) {
	backoff := k8s.DefaultRetryBackoff
	backoff.OnRound = logRetryRound(logf)
	namespaces := report.FailedNamespaces
	if report.ListFailed {
		logf("project namespace access: retrying the namespace list")
		listed, err := client.RetryListProjectNamespaces(context.Background(), backoff)
		if err != nil {
			logf("WARN: project namespace access: the namespace list never worked: %v", err)
			return
		}
		namespaces = listed
	}
	if len(namespaces) == 0 {
		return
	}
	logf("project namespace access: retrying %d namespace(s) that could not be bound", len(namespaces))
	remaining := client.RetryProjectAccess(context.Background(), namespaces, backoff)
	logf("project namespace access: retry finished, %d namespace(s) still unbound: %v", len(remaining), remaining)
}

// retryLogEvery is how often a round that left namespaces unbound is logged after the first.
const retryLogEvery = 10

// logRetryRound logs what still fails on the first round and every retryLogEvery-th after it,
// so a fault that never clears is visible without a line per round.
func logRetryRound(logf func(string, ...any)) func(round int, failed map[string]error) {
	return func(round int, failed map[string]error) {
		if round%retryLogEvery != 1 {
			return
		}
		var reasons []string
		for _, name := range slices.Sorted(maps.Keys(failed)) {
			reasons = append(reasons, fmt.Sprintf("%s: %v", name, failed[name]))
		}
		logf("WARN: project namespace access: round %d, %d namespace(s) still unbound: %s", round, len(failed), strings.Join(reasons, "; "))
	}
}

// projectAccessBackfillBudget bounds the background binding of existing project namespaces.
const projectAccessBackfillBudget = 5 * time.Minute

// buildDocumentBrowser wires the document browser, which reaches a project's
// gateway as its own Mongo login from vault. It needs Kubernetes, or a single
// host's engine, to find the gateway and its CA; without either it mounts nothing.
func buildDocumentBrowser(k8sClient k8s.KubeClient, docker provisioner.DockerClient, vc vaultclient.VaultClient, store storage.InstanceStore) *handler.DocumentBrowserHandler {
	connector := buildDocumentConnector(k8sClient, docker, vc, store)
	if connector == nil {
		return nil
	}
	return handler.NewDocumentBrowserHandler(docbrowser.NewService(connector, docbrowser.Options{}))
}

// buildDocumentConnector reaches a project's gateway as the document
// browser's login, or is nil without a vault and a way to find gateways.
func buildDocumentConnector(k8sClient k8s.KubeClient, docker provisioner.DockerClient, vc vaultclient.VaultClient, store storage.InstanceStore) *docbrowser.GatewayConnector {
	if vc == nil || (k8sClient == nil && docker == nil) {
		return nil
	}
	config := docbrowser.GatewayConnectorConfig{Projects: store, Credentials: vc, Cluster: k8sClient}
	if docker != nil {
		config.SingleHost = singleHostGateways{docker: docker}
	}
	return docbrowser.NewGatewayConnector(config)
}

// buildSnapshotService exports through the gateway connector when there is
// one; without it a DocumentDB project's export is refused (EXC-531).
// The one-dump-per-project rule lives in the platform database when there is one, so
// every replica honours it; a crash's leftovers are cleared from the spool first.
func buildSnapshotService(cfg config.AppConfig, lifecycleLock func(int64) storage.LeaderLock, store storage.InstanceStore, k8sClient k8s.KubeClient,
	connector *docbrowser.GatewayConnector) *service.SnapshotService {
	snapshots := service.NewSnapshotService(store, k8sClient)
	snapshots.SetSpool(cfg.SnapshotSpoolPath, cfg.SnapshotSpoolMaxBytes)
	if err := snapshots.PurgeSpool(); err != nil {
		log.Printf("ERROR: %v", err)
	}
	if lifecycleLock != nil {
		snapshots.SetExportLocker(service.NewLeaseExportLocker(lifecycleLock))
		snapshots.SetMaxConcurrentExports(snapshotExportCap(cfg.PlatformDBMaxConns))
	}
	if connector != nil {
		snapshots.SetDocumentDumper(connector)
	}
	return snapshots
}

// buildDBEndpointService wires a project's database endpoint (EXC-410):
// the in-cluster address and CA every project has, and — with an endpoint
// domain configured — the port allocator in the platform database and the
// per-project LoadBalancer Service that publishes it. Without a domain it
// describes the in-cluster half only and refuses to publish (EXC-528).
//
// It returns nil for a provisioner with no Kubernetes behind it, or a
// platform store that cannot hold the allocator. Callers then carry no
// endpoint step at all, rather than one that is present and fails.
func buildDBEndpointService(cfg config.AppConfig, sqlStore storage.PlatformStore, instances storage.InstanceStore,
	k8sClient k8s.KubeClient, claimer service.ProjectOperationClaimer) *service.DBEndpointService {
	if cfg.ProvisionerMode != "k8s" {
		return nil
	}
	endpoints, ok := sqlStore.(storage.DatabaseEndpointStore)
	if !ok {
		log.Print("WARN: public database endpoints disabled: the platform store does not hold the port allocator")
		return nil
	}
	allowList, _ := sqlStore.(storage.DBSourceAllowListStore)
	endpointSvc := service.NewDBEndpointService(service.DBEndpointServiceConfig{
		Endpoints:    endpoints,
		Instances:    instances,
		Kube:         k8sClient,
		DomainSuffix: cfg.DBEndpointDomain,
		Ports:        cfg.DBEndpointPorts,
		Quarantine:   cfg.DBEndpointPortQuarantine,
		SharedIPKey:  cfg.DBEndpointSharedIPKey,
		Claimer:      claimer,
		AllowList:    allowList,
		Flags:        cfg.Features(),
	})
	endpointSvc.SetOrgGuard(newOrgGuard(instances, sqlStore))
	if bans, ok := sqlStore.(storage.DBBanStore); ok {
		endpointSvc.UseBans(bans, cfg.Features(), cfg.DBEdgeDatapath)
	}
	return endpointSvc
}

// buildProvisionerFactory selects the K8s (CNPG) or Docker provisioner based
// on PROVISIONER_MODE and returns the factory plus the docker client (nil
// when not in docker mode).
// dbBindAddr picks the host IP for published DB container ports: 0.0.0.0 when
// the operator opts into public exposure, otherwise 127.0.0.1 (internal only).
func dbBindAddr(cfg config.AppConfig) string {
	if cfg.DockerDBPublic {
		return "0.0.0.0"
	}
	return "127.0.0.1"
}

// appsWaitForHostFirewall says whether apps are held until the host firewall is healthy;
// HOST_FIREWALL=off turns that off.
func appsWaitForHostFirewall(cfg config.AppConfig) bool {
	return cfg.HostFirewallContainer != "" && os.Getenv("HOST_FIREWALL") != "off"
}

func buildProvisionerFactory(cfg config.AppConfig, k8sClient k8s.KubeClient, sqlStore storage.PlatformStore) (*provisioner.Factory, provisioner.DockerClient) {
	if cfg.ProvisionerMode == "docker" {
		dockerClient, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{
			Host:              cfg.DockerHost,
			CertPath:          cfg.DockerCertPath,
			TLSVerify:         cfg.DockerTLSVerify,
			BindAddress:       dbBindAddr(cfg),
			Network:           cfg.DockerNetwork,
			FirewallContainer: cfg.HostFirewallContainer,
		})
		if err != nil {
			log.Fatalf("docker provisioner: %v", err)
		}
		log.Printf("Provisioner mode: docker (host=%s)", cfg.DockerHost)
		dockerProvisioner := newDockerPostgres(cfg, dockerClient)
		mysql := provisioner.NewDockerMySQLProvisioner(dockerClient)
		ports := mustSingleHostPorts(cfg, sqlStore)
		mysql.SetHostPorts(ports)
		dockerProvisioner.SetHostPorts(ports)
		watcher, err := dockerWatcherConfig(cfg)
		if err != nil {
			log.Fatalf("docker provisioner: %v", err)
		}
		dockerProvisioner.SetWatcher(watcher)
		return provisioner.NewFactory(dockerProvisioner, mysql), dockerClient
	}
	return buildK8sFactory(cfg, k8sClient), nil
}

// newDockerPostgres is a single host's Postgres provisioner; its new projects
// carry statement statistics while slowqueries is on (EXC-673).
func newDockerPostgres(cfg config.AppConfig, client provisioner.DockerClient) *provisioner.DockerPostgreSQLProvisioner {
	pg := provisioner.NewDockerPostgreSQLProvisioner(client)
	pg.SetDeletionPoller(deletionPoller())
	pg.SetQueryStats(queryStatsOn(cfg))
	pg.SetDocumentDBRealtime(documentDBRealtimeOn(cfg))
	return pg
}

// dockerWatcherConfig is the CDC watcher a single host runs per project
// (EXC-612); no WATCHER_IMAGE runs none, and an image without its bus is refused.
func dockerWatcherConfig(cfg config.AppConfig) (provisioner.DockerWatcherConfig, error) {
	if cfg.WatcherImage == "" {
		return provisioner.DockerWatcherConfig{}, nil
	}
	if cfg.WatcherNatsURL == "" || cfg.DockerCDCNetwork == "" {
		return provisioner.DockerWatcherConfig{}, errors.New("WATCHER_IMAGE needs WATCHER_NATS_URL and DOCKER_CDC_NETWORK: where its watchers reach NATS")
	}
	return provisioner.DockerWatcherConfig{
		Image: cfg.WatcherImage, DocumentImage: cfg.DocumentDBWatcherImage,
		NatsURL: cfg.WatcherNatsURL, Network: cfg.DockerCDCNetwork, Stream: cfg.NatsCDCStream,
	}, nil
}

// documentDBRealtimeOn is the documentdbrealtime feature: whether new
// DocumentDB projects are set up for realtime (EXC-929).
func documentDBRealtimeOn(cfg config.AppConfig) bool {
	return features.Enabled(context.Background(), cfg.Features(), features.DocumentDBRealtime)
}

// buildK8sFactory registers CNPG for Postgres and MOCO for MySQL (ADR 0041).
func buildK8sFactory(cfg config.AppConfig, k8sClient k8s.KubeClient) *provisioner.Factory {
	log.Println("Provisioner mode: k8s (CNPG)")
	pgProvisioner := provisioner.NewPostgreSQLProvisioner(k8sClient, cfg.WatcherChartPath)
	pgProvisioner.SetWatcherImage(cfg.WatcherImage)
	pgProvisioner.SetDocumentWatcherImage(cfg.DocumentDBWatcherImage)
	pgProvisioner.SetDocumentDBRealtime(documentDBRealtimeOn(cfg))
	pgProvisioner.SetPublicDomainSuffix(cfg.DBEndpointDomain)
	pgProvisioner.SetQueryStats(queryStatsOn(cfg))
	pgProvisioner.SetDeletionPoller(deletionPoller())
	mysql := provisioner.NewMySQLProvisioner(k8sClient)
	mysql.SetBackupPathStyle(backupUsePathStyle())
	mysql.SetPublicDomainSuffix(cfg.DBEndpointDomain)
	return provisioner.NewFactory(pgProvisioner, mysql)
}

// mysqlIdleActivity is what the idle sweep judges MySQL projects by: their
// clients' work read from mysqld (EXC-588, EXC-592), behind the mysql feature.
// Without it MySQL projects are never paused for idleness.
func mysqlIdleActivity(cfg config.AppConfig, mysql service.MySQLWorkReader) service.EngineActivityReader {
	if mysql == nil || !mysqlCreationAllowed(cfg) {
		return nil
	}
	return service.NewMySQLEngineActivity(mysql)
}

// mysqlCreationAllowed is the mysql feature: whether new MySQL projects may be
// created. Existing ones are paused, resumed and deleted either way.
func mysqlCreationAllowed(cfg config.AppConfig) bool {
	return features.Enabled(context.Background(), cfg.Features(), features.MySQL)
}

// Teardown wait budget. CNPG finalizers plus PVC release routinely take a
// couple of minutes on a busy node.
const (
	deletionPollInterval = 2 * time.Second
	defaultDeletionWait  = 5 * time.Minute
)

// deletionPoller bounds how long a teardown waits for the project's
// resources to actually disappear. Clusters with slow storage detach need a
// longer budget than the default; DELETION_WAIT_TIMEOUT (a Go duration, e.g.
// "10m") raises it. An unparseable value is fatal rather than silently
// falling back — an operator who set it meant it.
func deletionPoller() provisioner.Poller {
	poller := provisioner.NewPoller(deletionPollInterval, defaultDeletionWait)
	raw := os.Getenv("DELETION_WAIT_TIMEOUT")
	if raw == "" {
		return poller
	}
	timeout, err := time.ParseDuration(raw)
	if err != nil || timeout <= 0 {
		log.Fatalf("DELETION_WAIT_TIMEOUT must be a positive Go duration, got %q", raw)
	}
	poller.Timeout = timeout
	return poller
}

// buildPausers picks the pausers out of the factory: Postgres by the
// deployment mode it runs in, every other engine by its own type, so a
// MySQL project is never paused by the Postgres provisioner (ADR 0041).
func buildPausers(cfg config.AppConfig, factory *provisioner.Factory) (
	map[domain.DeploymentMode]provisioner.Pauser, map[domain.DatabaseType]provisioner.Pauser) {
	byMode := map[domain.DeploymentMode]provisioner.Pauser{}
	byEngine := map[domain.DatabaseType]provisioner.Pauser{}
	for _, p := range factory.Registered() {
		pauser, ok := p.(provisioner.Pauser)
		if !ok {
			continue
		}
		if p.SupportedType() != domain.PostgreSQL {
			byEngine[p.SupportedType()] = pauser
			continue
		}
		if cfg.ProvisionerMode == "docker" {
			byMode[domain.ModeDocker] = pauser
		} else {
			byMode[domain.ModeK8s] = pauser
		}
	}
	return byMode, byEngine
}

// envOr returns os.Getenv(key) or fallback when empty. Local helper to keep
// main.go's per-feature config blocks readable.
func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// buildEmailSender picks the email provider from EMAIL_PROVIDER env.
// Supported values: "ses" (default — back-compat), "resend", "smtp", "noop".
// Falls back to noop on unrecognised values or missing creds so the
// platform still boots and email-dependent handlers return 503.
//
// SES creds: SES_ACCESS_KEY_ID + SES_SECRET_ACCESS_KEY (k8s secret ses-creds)
// Resend creds: RESEND_API_KEY (k8s secret resend-creds, or env directly)
// SMTP: SMTP_HOST [+ SMTP_PORT, SMTP_TLS, SMTP_USERNAME, SMTP_PASSWORD, SMTP_CA_FILE]
// Common: EMAIL_FROM_ADDRESS / EMAIL_FROM_NAME (or legacy SES_FROM_*)
func buildEmailSender(cfg config.AppConfig) email.Sender {
	provider := cfg.EmailProvider
	if provider == "" {
		provider = "ses" // back-compat default when the operator named none
	}
	switch provider {
	case "noop":
		log.Printf("INFO: EMAIL_PROVIDER=noop, email features will return 503")
		return email.NewNoopSender()
	case "resend":
		return buildResendSender(cfg)
	case "smtp":
		sender, err := buildSMTPSender(cfg)
		if err != nil {
			log.Fatalf("email: %v", err)
		}
		return sender
	case "ses":
		return buildSESSender(cfg)
	default:
		log.Printf("WARN: unknown EMAIL_PROVIDER=%q, falling back to noop", provider)
		return email.NewNoopSender()
	}
}

func buildSESSender(cfg config.AppConfig) email.Sender {
	keyID := cfg.SESAccessKeyID
	secret := cfg.SESSecretAccessKey
	region := cfg.SESRegion
	if keyID == "" || secret == "" {
		log.Printf("INFO: SES not configured, email features will return 503")
		return email.NewNoopSender()
	}
	if region == "" {
		region = "us-east-1"
	}
	from := envOr("SES_FROM_ADDRESS", envOr("EMAIL_FROM_ADDRESS", cfg.EmailFromAddress))
	fromName := envOr("SES_FROM_NAME", envOr("EMAIL_FROM_NAME", cfg.EmailFromName))
	sender, err := email.NewSESSender(email.SESConfig{
		AccessKeyID:      keyID,
		SecretAccessKey:  secret,
		Region:           region,
		DefaultFrom:      from,
		DefaultFromName:  fromName,
		ConfigurationSet: cfg.SESConfigurationSet,
		SendsPerSecond:   14,
	})
	if err != nil {
		log.Printf("WARN: SES sender init failed (%v); falling back to noop", err)
		return email.NewNoopSender()
	}
	log.Printf("INFO: SES sender configured (region=%s from=%s)", region, from)
	return sender
}

func buildResendSender(cfg config.AppConfig) email.Sender {
	apiKey := cfg.ResendAPIKey
	if apiKey == "" {
		log.Printf("INFO: RESEND_API_KEY not set, email features will return 503")
		return email.NewNoopSender()
	}
	from := envOr("RESEND_FROM_ADDRESS", envOr("EMAIL_FROM_ADDRESS", cfg.EmailFromAddress))
	fromName := envOr("RESEND_FROM_NAME", envOr("EMAIL_FROM_NAME", cfg.EmailFromName))
	rate := 2 // free tier; production tier raises via RESEND_RATE_PER_SEC
	if v := os.Getenv("RESEND_RATE_PER_SEC"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			rate = n
		}
	}
	sender, err := email.NewResendSender(email.ResendConfig{
		APIKey:          apiKey,
		DefaultFrom:     from,
		DefaultFromName: fromName,
		SendsPerSecond:  rate,
	})
	if err != nil {
		log.Printf("WARN: Resend sender init failed (%v); falling back to noop", err)
		return email.NewNoopSender()
	}
	log.Printf("INFO: Resend sender configured (from=%s rate=%d/s)", from, rate)
	return sender
}

// buildStorageService constructs the storage service on the customer file
// store (STORAGE_*), a bucket and key apart from backups (EXC-560). Without
// it we return nil and main.go skips mounting the /storage routes. Quota
// defaults match what's documented in OPERATOR.md / values-prod.yaml.
func buildStorageService(cfg config.AppConfig, sqlStore storagesvc.BucketStore) *storagesvc.Service {
	files := cfg.FileStorage
	if files.AccessKeyID == "" || files.SecretAccessKey == "" || files.Endpoint == "" || files.Bucket == "" {
		log.Printf("INFO: file storage (STORAGE_*) not configured, storage feature disabled")
		return nil
	}
	r2, err := storagesvc.NewR2Client(storagesvc.R2Config{
		AccessKeyID:      files.AccessKeyID,
		SecretAccessKey:  files.SecretAccessKey,
		Endpoint:         files.Endpoint,
		Region:           files.Region,
		Bucket:           files.Bucket,
		PublicURL:        cfg.StoragePublicURL,
		InternalEndpoint: files.InternalEndpoint,
	})
	if err != nil {
		log.Printf("WARN: R2 client init failed: %v", err)
		return nil
	}
	// Per-tier quotas — kept here rather than in config.AppConfig because
	// they're rarely changed and tied to product copy. Operators can
	// override via a v1.2 config knob if needed.
	tierQuotas := map[string]int64{
		"free":       1 * 1024 * 1024 * 1024,        // 1 GiB
		"standard":   50 * 1024 * 1024 * 1024,       // 50 GiB
		"enterprise": 1 * 1024 * 1024 * 1024 * 1024, // 1 TiB
	}
	log.Printf("INFO: file storage configured (endpoint=%s bucket=%s)", files.Endpoint, files.Bucket)
	return storagesvc.NewService(sqlStore, r2, tierQuotas)
}

// wireDocumentDBInstalled hands the installation's DocumentDB setting to
// provisioning and restore, which refuse DocumentDB without it (EXC-394).
func wireDocumentDBInstalled(cfg config.AppConfig, provSvc *service.ProvisioningService, backups *handler.BackupHandler) {
	provSvc.SetDocumentDBEnabled(cfg.DocumentDBEnabled)
	backups.SetDocumentDBEnabled(cfg.DocumentDBEnabled)
}

// wireDocumentPermissions lets the permission writes and the collection
// declarations judge each other with the engine's rules (EXC-930): a permission
// that names an undeclared collection is refused, and so is a declaration that
// would leave a saved rule the engine refuses.
func wireDocumentPermissions(provSvc *service.ProvisioningService, permissionHandler *handler.PermissionHandler,
	permissionStore storage.PermissionStore) {
	provSvc.SetDocumentPermissions(permissionStore)
	permissionHandler.SetDocumentGuard(provSvc)
}

// lifecycleLockOf is the store's lifecycle lock source (a pool of its own), nil for a store without one.
func lifecycleLockOf(store any) func(int64) storage.LeaderLock {
	if locks, ok := store.(interface {
		LifecycleLock(int64) storage.LeaderLock
	}); ok {
		return locks.LifecycleLock
	}
	return nil
}

// innerLockOf is the store's pool for locks taken inside an operation (secrets, the storage
// budget, backup names, MySQL runs), nil for a store without one.
func innerLockOf(store any) func(int64) storage.LeaderLock {
	if locks, ok := store.(interface {
		InnerLock(int64) storage.LeaderLock
	}); ok {
		return locks.InnerLock
	}
	return nil
}

// snapshotExportCap is how many dumps run at once: a quarter of the platform pool size, at least
// one. Each holds a lifecycle-pool connection (half the pool) for its whole run, so the rest of
// that pool stays free for the other lifecycle operations.
func snapshotExportCap(platformPool int) int {
	return max(1, platformPool/4)
}

// watchInfraNames reports databases without stored infra names to the admin alerts. It runs
// once the alert table is attached, so nothing found earlier lands in the file-backed list.
func watchInfraNames(sqlStore storage.PlatformStore, alerts *infraNamesAlerts) {
	if watcher, ok := sqlStore.(interface {
		ObserveInfraNames(storage.InfraNamesObserver)
	}); ok {
		watcher.ObserveInfraNames(alerts)
	}
}

// databaseKeyResolver resolves db- ids to internal keys from the alias table, and
// drops what it cached whenever a database is created or deleted. A store without
// the table (a test double) yields nil: db- ids then simply do not resolve.
func databaseKeyResolver(stores any) *dbid.Resolver {
	lookup, ok := stores.(dbid.Lookup)
	if !ok {
		return nil
	}
	resolver := dbid.NewResolver(lookup, dbid.Options{})
	if listener, ok := stores.(interface{ SetAliasListener(func(string)) }); ok {
		listener.SetAliasListener(resolver.InvalidateKey)
	}
	return resolver
}

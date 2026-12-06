package main

import (
	"context"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/adminaccess"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"log"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"slices"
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
	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/dbid"
	"github.com/excalibase/provisioning-poc/internal/docbrowser"
	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/imagedigest"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/mcpserver"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/permissions"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/readiness"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/excalibase/provisioning-poc/internal/trust"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/excalibase/provisioning-poc/internal/wiring"
	"github.com/excalibase/provisioning-poc/pkg/kmsseal"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	"github.com/go-chi/chi/v5"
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

// newDBAllowListHandler starts without its service, which is wired once built.
func newDBAllowListHandler(sqlStore any) *handler.DBAllowListHandler {
	audit, _ := sqlStore.(interface {
		LogAudit(ctx context.Context, entry *domain.AuditEntry) error
	})
	return handler.NewDBAllowListHandler(nil, audit)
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

// envOr returns os.Getenv(key) or fallback when empty. Local helper to keep
// main.go's per-feature config blocks readable.
func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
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

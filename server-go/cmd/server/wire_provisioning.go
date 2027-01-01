package main

import (
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"

	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/natsauth"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/nats-io/nats.go"
)

// startRoleCertificateRenewer keeps the platform roles' client certificates
// ahead of expiry (EXC-410); one replica renews at a time.
func startRoleCertificateRenewer(cfg config.AppConfig, sqlStore storage.PlatformStore, store storage.InstanceStore,
	k8sClient k8s.KubeClient, vc vaultclient.VaultClient, provSvc *service.ProvisioningService, route alertRoute) func() {
	if k8sClient == nil || vc == nil || cfg.ProvisionerMode == singleHostMode {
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

// copiesReconcilerConfig is what the copies reconcile tends.
func copiesReconcilerConfig(store storage.InstanceStore, k8sClient k8s.KubeClient,
	provSvc *service.ProvisioningService) service.CopiesReconcilerConfig {
	return service.CopiesReconcilerConfig{Instances: store, Kube: k8sClient, CopiesOn: provSvc.PerDatabaseCopies,
		Claimer: provSvc, LateSessions: provSvc, Filling: provSvc}
}

// startCopiesReconciler raises a three-copy database's replication rule once
// every copy is ready and keeps the recorded copies true (EXC-952); one replica
// runs it, and it never lowers a rule.
func startCopiesReconciler(cfg config.AppConfig, sqlStore storage.PlatformStore, store storage.InstanceStore,
	k8sClient k8s.KubeClient, provSvc *service.ProvisioningService) func() {
	if k8sClient == nil || cfg.ProvisionerMode == singleHostMode {
		return func() {
			// a single host runs one copy, which has nothing to raise
		}
	}
	reconciler := service.NewCopiesReconciler(copiesReconcilerConfig(store, k8sClient, provSvc))
	log.Printf("Copies reconcile started (every %s)", copiesReconcileInterval)
	stopCopies := reconciler.Start(context.Background(), service.NewLeadership(leaderLock(sqlStore, copiesReconcileLockID)), copiesReconcileInterval)
	// Planned plan changes resize the same clusters, on the same installs (EXC-1086).
	stopPlanChanges := startPlanChanges(sqlStore, provSvc)
	return func() {
		stopCopies()
		stopPlanChanges()
	}
}

const (
	copiesReconcileLockID   int64 = 0x6370_7972_6563_0952
	copiesReconcileInterval       = 2 * time.Minute
)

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
	judgesIdle := cfg.AutoPauseEnabled
	if !judgesIdle {
		log.Println("Idle auto-pause disabled (EXCALIBASE_AUTOPAUSE_ENABLED); the sweep still retries stuck pauses and resumes")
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
		IdleDisabled:    !judgesIdle,
		Escalator:       escalator,
		Notifier: service.NewIdleWarnEmail(service.IdleWarnEmailConfig{
			Users:        sqlStore,
			Sender:       sender,
			ProductName:  cfg.EmailProductName,
			DashboardURL: studioURL(cfg),
		}),
	})
	provSvc.WireIdleActivity(scheduler, sqlStore)
	scheduler.Start(context.Background())
	log.Printf("Idle auto-pause sweep started (every %s; warning at N-1 days, pause at N per tier)", cfg.AutoPauseInterval)
	return scheduler.Stop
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
	provSvc := newProvisioningService(store, factory, k8sClient)
	provSvc.SetOrgGuard(newOrgGuard(cfg.ProvisioningReplicas, store, sqlStore))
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
	if mysqlCreationClosed(cfg) {
		provSvc.CloseMySQLCreation()
	}
	provSvc.SetQueryStats(true)
	provSvc.SetTierStore(sqlStore)
	provSvc.SetStorageClassPolicy(cfg.TenantStorageClassPolicy())
	provSvc.SetSelfHostedMode(!cfg.IsCloud())
	provSvc.SetCapacityHeadroom(cfg.CapacityHeadroomPercent)
	if cfg.ProvisionerMode == singleHostMode {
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
		gate := queueGate(cfg, pg, clusterClientOf(cfg, k8sClient))
		lifecycleClaimer = openJobClaimer(service.NewNestingOperationClaimer(
			pg.LifecycleLock, pg.InnerLock, pgstore.InnerLockConns(cfg.PlatformDBMaxConns)), pg, gate)
		provSvc.SetRemovalGate(gate.Older)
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
	// A database removed with its backups kept is dumped into a held backup first (EXC-944).
	wireHeldBackupWriter(sqlStore, provSvc, k8sClient, dockerClientRef, cfg.Features())
	startRecovery(provSvc)
	if name := os.Getenv(publicationNameEnv); name != "" {
		provSvc.SetPublicationName(name)
	}
	if dockerClientRef != nil {
		provSvc.SetDockerClient(dockerClientRef)
	}
	provSvc.SetLokiURL(cfg.LokiURL)
	startLogPlanSweep(context.Background(), cfg, provSvc, k8sClient, leaderLock(sqlStore, logPlanSweepLockID))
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
		EveryNode:    cfg.DBEdgeNodes == config.DBEdgeNodesAll,
	})
	endpointSvc.SetOrgGuard(newOrgGuard(cfg.ProvisioningReplicas, instances, sqlStore))
	if bans, ok := sqlStore.(storage.DBBanStore); ok && cfg.DBGuardOffered() {
		endpointSvc.UseBans(bans, cfg.DBEdgeDatapath)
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

func buildProvisionerFactory(cfg config.AppConfig, k8sClient k8s.KubeClient, sqlStore storage.PlatformStore) (*provisioner.Factory, provisioner.DockerClient) {
	if cfg.ProvisionerMode == singleHostMode {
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
	pg.SetQueryStats(true)
	pg.SetDocumentDBRealtime(true)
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

// buildK8sFactory registers CNPG for Postgres and MOCO for MySQL (ADR 0041).
func buildK8sFactory(cfg config.AppConfig, k8sClient k8s.KubeClient) *provisioner.Factory {
	log.Println("Provisioner mode: k8s (CNPG)")
	pgProvisioner := provisioner.NewPostgreSQLProvisioner(k8sClient, cfg.WatcherChartPath)
	pgProvisioner.SetWatcherImage(cfg.WatcherImage)
	pgProvisioner.SetDocumentWatcherImage(cfg.DocumentDBWatcherImage)
	pgProvisioner.SetDocumentDBRealtime(true)
	pgProvisioner.SetPublicDomainSuffix(cfg.DBEndpointDomain)
	pgProvisioner.SetQueryStats(true)
	pgProvisioner.SetDeletionPoller(deletionPoller())
	mysql := provisioner.NewMySQLProvisioner(k8sClient)
	mysql.SetBackupPathStyle(backupUsePathStyle())
	mysql.SetPublicDomainSuffix(cfg.DBEndpointDomain)
	return provisioner.NewFactory(pgProvisioner, mysql)
}

// mysqlCreationClosed is whether new MySQL projects are refused: on Kubernetes
// without the MOCO operator their build could only fail after the project exists.
func mysqlCreationClosed(cfg config.AppConfig) bool {
	return !cfg.MySQLCreationOn()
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
		if cfg.ProvisionerMode == singleHostMode {
			byMode[domain.ModeDocker] = pauser
		} else {
			byMode[domain.ModeK8s] = pauser
		}
	}
	return byMode, byEngine
}

// wireDocumentDBInstalled hands the installation's DocumentDB setting to
// provisioning and restore, which refuse DocumentDB without it (EXC-394). It
// also tells the backup schedules whether this is the hosted platform, whose
// plans limit them (EXC-1045; provisioning reads the same mode).
func wireDocumentDBInstalled(cfg config.AppConfig, provSvc *service.ProvisioningService, backups *handler.BackupHandler) {
	provSvc.SetDocumentDBEnabled(cfg.DocumentDBEnabled)
	backups.SetDocumentDBEnabled(cfg.DocumentDBEnabled)
	backups.SetHosted(cfg.IsCloud())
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

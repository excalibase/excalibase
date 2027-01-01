package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/docbrowser"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/objectcreds"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// The store main hands wireInPlaceRestore is the platform store, which keeps the record of revoked keys.
var _ service.KeyRevocations = storage.PlatformStore(nil)

// wireInPlaceRestore lets a project's database be replaced from its own
// backups (EXC-568). It holds the same lifecycle lease as pause and deletion,
// and the pools holding connections to the replaced database are told.
func wireInPlaceRestore(backupSvc *service.BackupService, provSvc *service.ProvisioningService,
	store storage.InstanceStore, vc vaultclient.VaultClient, alerter service.RestoreAlerter, observers ...service.StatusObserver) {
	// The record of revoked API keys is the platform store's; a restore fails without it (EXC-1292).
	if record, ok := store.(service.KeyRevocations); ok {
		provSvc.SetKeyRevocations(record)
	}
	provSvc.SetRestoreAlerter(alerter)
	provSvc.SetRestoreWriteResumer(backupSvc.ResumeWrites)
	provSvc.SetRestoreOpeningFinisher(backupSvc.FinishOpening, backupSvc.BackUpOpened, observers...)
	backupSvc.SetRemovalGate(removalGateOf(provSvc))
	backupSvc.SetInPlaceRestore(service.NewInPlaceRestore(service.InPlaceRestoreConfig{
		Projects:  provSvc,
		Instances: store,
		Probe:     service.NewVaultDatabaseProbe(vc).WithInstances(store),
		Observers: observers,
		Alerter:   alerter,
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
	orchestrator.SetOrgGuard(newOrgGuard(cfg.ProvisioningReplicas, store, sqlStore))
	// A restore into a new project whose process stopped has what it made removed, so it can be started again.
	if settler, ok := slots.(service.RestoreTargetSettler); ok {
		orchestrator.SetTargetSettler(settler)
	}
	backupSvc := deps.backupHandler.Service()
	backupSvc.SetOrgGuard(newOrgGuard(cfg.ProvisioningReplicas, store, sqlStore))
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
	if err := objectcreds.ValidateRenewWindow(cfg.BackupCredentialsTTL, cfg.BackupRenewWithin(), cfg.BackupCredentialsRenewInterval); err != nil {
		log.Fatalf("BACKUP_CREDENTIALS_RENEW_WITHIN: %v", err)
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
		Minter:      minter,
		OpenStore:   service.AWSObjectDeleterFactory(backupUsePathStyle()),
		TTL:         cfg.BackupCredentialsTTL,
		RenewWithin: cfg.BackupRenewWithin(),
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
	if issuer == nil || k8sClient == nil || cfg.ProvisionerMode == singleHostMode {
		return func() {
			// no Kubernetes project holds a temporary credential to renew
		}
	}
	lock := leaderLock(sqlStore, backupCredentialRenewLockID)
	renewer := service.NewBackupCredentialRenewer(service.BackupCredentialRenewerConfig{
		Instances: store, Kube: k8sClient, Storage: provSvc, Issuer: issuer,
	})
	wireRenewalAlerts(cfg, renewer, alerts, adminAlertNotifier(cfg, sqlStore, mail, alerts))
	log.Printf("Backup credential renewal started (every %s; credentials live %s, renewed once less than %s is left)",
		cfg.BackupCredentialsRenewInterval, cfg.BackupCredentialsTTL, cfg.BackupRenewWithin())
	return renewer.Start(context.Background(), service.NewLeadership(lock), cfg.BackupCredentialsRenewInterval)
}

// alertRoute is where a renewer's platform alerts are raised and mailed.
type alertRoute struct {
	alerts *service.AlertingService
	mail   email.Sender
}

// backupCredentialRenewLockID is the advisory lock the renewer leads on.
const backupCredentialRenewLockID int64 = 0x0b4c_2e76_e476_91d3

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
	if err != nil {
		return storage.ReadFailed(theProject, err)
	}
	if inst == nil {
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
	var reload func() (string, string, bool)
	// BACKUP_KEY_DIR: a mounted Secret's files, which follow a rotated key without a restart (EXC-1061).
	if dir := os.Getenv("BACKUP_KEY_DIR"); dir != "" {
		reload = service.BackupKeyFromDir(dir)
	}
	return &service.BackupDefaults{
		KeyReload:       reload,
		AccessKeyID:     cfg.BackupAccessKeyID,
		SecretAccessKey: cfg.BackupSecretAccessKey,
		Endpoint:        cfg.BackupEndpoint,
		Bucket:          cfg.BackupBucket,
		Region:          cfg.BackupRegion,
	}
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

// wireRestoreHistory has a restore to a time checked against the restores that failed (EXC-1268).
func wireRestoreHistory(adapter *service.K8sBackupAdapter, sqlStore storage.PlatformStore) {
	if sqlStore == nil {
		return
	}
	if history, ok := sqlStore.RestoreJobs().(service.InPlaceRestoreHistory); ok {
		adapter.SetRestoreHistory(history)
	}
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
	k8sAdapter.SetQueryStats(true)
	k8sAdapter.SetArchiveReader(service.AWSArchiveReaderFactory(backupUsePathStyle()))
	wireRestoreHistory(k8sAdapter, sqlStore)
	if nameLock := innerLockOf(sqlStore); nameLock != nil {
		k8sAdapter.SetNameLock(nameLock)
	}
	adapters := map[domain.DeploymentMode]service.BackupAdapter{
		domain.ModeK8s: k8sAdapter,
	}

	if cfg.ProvisionerMode == singleHostMode && dockerClient != nil {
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
					dockerAdapter := hostPostgresBackupAdapter(sqlStore.BackupRecords(), mustSingleHostPorts(cfg, sqlStore), store, runner, uploader, defaults.Bucket, dockerClient, service.NewDockerStreamer(dockerSDK.RawClient()))
					dockerAdapter.SetQueryStats(true)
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

// publicationNameEnv names the realtime publication when it is not the default.
const publicationNameEnv = "REALTIME_PUBLICATION_NAME"

// buildSnapshotService exports through the gateway connector when there is
// one; without it a DocumentDB project's export is refused (EXC-531).
// The one-dump-per-project rule lives in the platform database when there is one, so
// every replica honours it; a crash's leftovers are cleared from the spool first.
func buildSnapshotService(cfg config.AppConfig, lifecycleLock func(int64) storage.LeaderLock, store storage.InstanceStore, k8sClient k8s.KubeClient,
	connector *docbrowser.GatewayConnector) *service.SnapshotService {
	snapshots := service.NewSnapshotService(store, k8sClient)
	if name := os.Getenv(publicationNameEnv); name != "" {
		snapshots.SetPublicationName(name)
	}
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

// snapshotExportCap is how many dumps run at once: a quarter of the platform pool size, at least
// one. Each holds a lifecycle-pool connection (half the pool) for its whole run, so the rest of
// that pool stays free for the other lifecycle operations.
func snapshotExportCap(platformPool int) int {
	return max(1, platformPool/4)
}

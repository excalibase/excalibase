package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"log"
	"maps"
	"net"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"k8s.io/apimachinery/pkg/api/resource"
)

const warnPersistFmt = "WARN: failed to persist instance state: %v"

type ProvisioningService struct {
	// maintenanceSkips says why the weekly updates last left a database alone; nil shows nothing (EXC-751).
	maintenanceSkips MaintenanceSkipReader
	// maintenanceChoices records that an owner chose whether to take part; nil records nothing (EXC-751).
	maintenanceChoices MaintenanceChoiceRecorder
	// projectCap is the plan budget's project count per plan (EXC-901); nil leaves the tier row's.
	projectCap ProjectCap
	// reserver admits and records a database resize before the cluster changes (EXC-901); nil skips it.
	reserver storage.ProjectBudgetStore
	// orgGuard refuses new projects and databases for an organisation whose owner is abuse-suspended (EXC-843); nil allows all.
	orgGuard   *orgguard.Guard
	promotions promotionHooks
	// singleHostLogs reads a single host's database container logs (EXC-670); nil refuses the search.
	singleHostLogs SingleHostLogs
	// hostLogStore is a single host's Loki (EXC-672); empty reads the engine log only.
	hostLogStore string
	// documentDBEnabled is whether this installation runs the DocumentDB
	// gateway plugin; off unless the installation says so (EXC-394).
	documentDBEnabled bool
	// mysqlCreation is the mysql feature: new MySQL projects may be created.
	// Existing ones are looked after either way (ADR 0041).
	mysqlCreation bool
	// schemaAlerts records a platform schema the reconcile left for an operator (EXC-821); nil only logs.
	schemaAlerts *AlertingService
	// queryStats is the slowqueries feature: new MySQL projects are granted
	// their digests at creation (EXC-654).
	queryStats bool
	// runInBackground starts an accepted project build; nil runs it on its own goroutine.
	runInBackground func(func())
	// buildTimeout overrides defaultBuildTimeout; zero keeps the default.
	buildTimeout time.Duration
	// imagePullTimeout overrides defaultImagePullTimeout; zero keeps the default.
	imagePullTimeout time.Duration
	rollbackRetries  rollbackRetrySchedule
	// retryEscalator alerts staff when an automatic retry keeps failing; nil is off.
	retryEscalator *RetryEscalator
	// storageBudget holds every database volume to the platform's share of its storage.
	storageBudget *storagebudget.Budget
	store         storage.InstanceStore
	// replicaBuilder builds read replicas (EXC-956); nil until the platform can.
	replicaBuilder ReplicaBuilder
	orgStore       storage.OrgStore // org slug lookup; provisioning refuses without it
	// quotaSync sizes a new project's namespace quota from its plan (EXC-524).
	quotaSync      func(ctx context.Context, projectID string) error
	tierStore      storage.TierConfigStore // optional; DB-backed tier specs, falls back to config defaults
	factory        *provisioner.Factory
	vault          vaultclient.VaultClient  // optional
	k8sClient      k8s.KubeClient           // optional, for role creation via pod exec
	dockerClient   provisioner.DockerClient // optional, for role creation via container exec (Docker mode)
	natsCreds      *NatsCredentialMinter    // optional, for project-scoped NATS credentials (EXC-324)
	selfHostedMode bool                     // skip tier enforcement
	// publicationName is the CDC publication created during role setup.
	// Must match watcher's publication_name config and graphql's
	// app.realtime.publication-name. Empty defaults to "cdc_watcher_pub".
	publicationName string
	// capacityHeadroomPercent is the % of node Allocatable held back as a
	// safety buffer when planning provisions. 0 means plan against full
	// Allocatable. Set via SetCapacityHeadroom from main.go config.
	capacityHeadroomPercent int

	// lokiURL is the cluster's Loki HTTP endpoint. When set, GetLogs
	// queries it instead of running kubectl-exec tail (the legacy path
	// hangs on busy clusters and only sees logs since pod start).
	lokiURL string
	// logRetention keeps project logs for their plan (EXC-659); nil keeps logs.retention for all.
	logRetention *logRetention

	// backupDefaults configures the platform-wide backup target. When
	// set, every new project gets backup enabled by default with these
	// credentials, unless the request explicitly overrides via
	// req.Backup. Wired from R2 creds in main.go so backups land in
	// Cloudflare R2 instead of the legacy floci/localstack mock.
	backupDefaults *BackupDefaults
	// backupCreds mints each Kubernetes project's temporary object-store
	// credentials; the platform key itself never reaches a namespace.
	backupCreds *BackupCredentialIssuer

	// storageClasses decides which StorageClass a project's database runs
	// on. Its zero value offers only the cluster's own default.
	storageClasses config.StorageClassPolicy

	// objectPurger clears the project's own object-store prefix. Nil when
	// storage is not configured: there is then no blob plane to clear, and
	// the teardown carries no purge step at all.
	objectPurger ProjectObjectPurger
	// appPurger removes the project's app records and their deploy history.
	appPurger ProjectAppPurger
	// sitePurger removes the project's sites and the Workers that serve them.
	sitePurger ProjectSitePurger
	// s3KeyPurger revokes a deleted project's S3 access keys (EXC-630).
	s3KeyPurger ProjectS3KeyPurger
	// siteRouter takes the project's sites offline while its deletion is pending.
	siteRouter ProjectSiteRouter
	// workloads stops a deleted project's apps and function runtime (EXC-567).
	workloads ProjectWorkloadStopper
	// workloadTeardown removes app workloads no namespace deletion takes (single host).
	workloadTeardown ProjectWorkloadTeardown
	// backupPurger deletes a project's backup objects on request at
	// deprovision time. nil means confirmDeleteBackups is refused.
	backupPurger *BackupPurger
	// backupSchedules runs a single host's Postgres projects' backups (EXC-593).
	backupSchedules BackupSchedules
	// deletionPauser stops a project for its deletion grace period.
	deletionPauser DeletionPauser
	// retainedBackups dates the kept backups of deleted projects for purging.
	retainedBackups storage.RetainedBackupStore
	deletionNow     func() time.Time
	// logDeletion queues a deleted project's stored log lines for removal (EXC-678).
	logDeletion projectLogDeletion

	// endpoints frees the project's public database endpoint. Nil when the
	// platform offers none, and the teardown then carries no such step.
	endpoints PublicEndpointReconciler

	// restoredSettings carries a source's API settings onto a restored copy.
	restoredSettings storage.RestoredSettingsStore
	migrationHistory MigrationHistoryCopier

	// activity seeds the last-seen marker for a newly registered project so
	// it is not a candidate for idle-pause the moment it exists. Optional.
	activity *ActivityRecorder

	// projectEvents announces a newly registered project to the data plane.
	// Optional; nil means no announcement is published.
	projectEvents ProjectEventPublisher

	// credVerifier proves a rotated password opens the project's database.
	// Credential rotation refuses to run without it: an unverified password
	// is not evidence of anything.
	credVerifier RoleCredentialVerifier
	// flags are the dark-feature switches; nil reads as all off.
	flags features.Flags
	// documentPermissions are the saved permissions a DocumentDB declaration is judged against.
	documentPermissions DocumentPermissionSource
	// documentSync remembers what the engine-record sync last said of each project.
	documentSync documentSyncState
	// documentRecordBudget replaces the default time one project's record work may take; tests only.
	documentRecordBudget time.Duration
	// syncLog is where the sync reports; log.Printf unless a test replaces it.
	syncLog func(format string, args ...any)
	// mongoIdentWait bounds the wait for a Mongo user's peer line to load (EXC-427).
	mongoIdentWait identWait

	// deletionClaimer grants one teardown at a time per project. Lazily set
	// to the in-process claimer; multi-replica deployments wire the
	// advisory-lock one so the claim holds across them.
	deletionClaimer ProjectOperationClaimer
	claimerOnce     sync.Once
	// projectReadTimeout bounds the project read made under a lifecycle lock; zero uses the default.
	projectReadTimeout time.Duration
	// deletionObservers are told the moment a project is claimed for
	// teardown, so in-process caches of "is this project still live" stop
	// serving it without waiting for their own expiry. Optional.
	deletionObservers []DeletionObserver
	// credentialObservers are told when a role's password is replaced.
	credentialObservers []CredentialObserver

	// retryAttempts and projectAudit keep the attempts at retrying a failed
	// project and their audit (EXC-762); without both a retry is refused.
	retryAttempts storage.RetryAttemptStore
	projectAudit  storage.ProjectAuditStore
	retryClock    func() time.Time

	// defaultDeploymentMode stamps inst.DeploymentMode at provision time
	// for the k8s + docker pipelines. Empty falls back
	// to ModeK8s so legacy callers keep their existing behaviour.
	defaultDeploymentMode domain.DeploymentMode
}

// BackupDefaults — platform-wide CNPG backup target. Credentials are what
// decide whether one is configured, and once they are given the endpoint and
// bucket are required too.
type BackupDefaults struct {
	AccessKeyID     string
	SecretAccessKey string
	Endpoint        string // e.g. https://<account_id>.r2.cloudflarestorage.com
	Bucket          string // e.g. excalibase-backups
	Region          string // R2 ignores; SDK requires non-empty. Default "auto".
	Schedule        string // five-field cron; default "0 2 * * *"
	RetentionDays   int    // default 7
}

func NewProvisioningService(store storage.InstanceStore, factory *provisioner.Factory, k8sClient k8s.KubeClient) *ProvisioningService {
	return &ProvisioningService{store: store, factory: factory, k8sClient: k8sClient}
}

func (s *ProvisioningService) SetVault(v vaultclient.VaultClient) {
	s.vault = v
}

// SetNatsCredentialMinter enables project-scoped NATS credentials. Nil keeps
// watchers unauthenticated, which the bus accepts because it does not check credentials.
func (s *ProvisioningService) SetNatsCredentialMinter(m *NatsCredentialMinter) {
	s.natsCreds = m
}

func (s *ProvisioningService) SetPublicationName(name string) {
	s.publicationName = name
}

func (s *ProvisioningService) PublicationName() string {
	if s.publicationName == "" {
		return "cdc_watcher_pub"
	}
	return s.publicationName
}

func (s *ProvisioningService) SetOrgStore(os storage.OrgStore) {
	s.orgStore = os
}

// SetTierStore wires the DB-backed tier-config source. Once wired it is the
// only source: a tier it cannot answer for is refused, never sized from the
// built-in catalogue. Unset, the built-in catalogue is the source.
// SetProjectQuotaSync wires the plan-sized namespace quota a project gets when
// it is created, restored or gains a database (EXC-524).
func (s *ProvisioningService) SetProjectQuotaSync(sync func(ctx context.Context, projectID string) error) {
	s.quotaSync = sync
}

func (s *ProvisioningService) SetTierStore(ts storage.TierConfigStore) {
	s.tierStore = ts
}

// ErrTierConfigUnavailable refuses an operation whose tier's size and limits
// cannot be read. A tier is never sized from values its source did not give.
var ErrTierConfigUnavailable = errors.New("the tier's configuration could not be read")

// tierConfig resolves a tier's resource spec from the DB-backed store, so admin
// edits take effect without a redeploy. The store is seeded with every tier
// and nothing deletes a row, so a missing row is a broken table, not a default.
func (s *ProvisioningService) tierConfig(ctx context.Context, tier domain.TierType) (config.TierConfig, error) {
	tc, err := s.storedTierConfig(ctx, tier)
	if err != nil {
		return config.TierConfig{}, err
	}
	return s.withArchiveTimeoutGuard(ctx, tier, tc), nil
}

// withArchiveTimeoutGuard gives the tier its built-in upload interval, which
// the tier_configs table has no column for, while FreeWALUpload is on, and
// none while it is off (EXC-784).
func (s *ProvisioningService) withArchiveTimeoutGuard(ctx context.Context, tier domain.TierType, tc config.TierConfig) config.TierConfig {
	tc.ArchiveTimeout = ""
	if !features.Enabled(ctx, s.flags, features.FreeWALUpload) {
		return tc
	}
	if builtin, err := config.GetTierConfig(tier); err == nil {
		tc.ArchiveTimeout = builtin.ArchiveTimeout
	}
	return tc
}

func (s *ProvisioningService) storedTierConfig(ctx context.Context, tier domain.TierType) (config.TierConfig, error) {
	if s.tierStore == nil {
		return config.GetTierConfig(tier)
	}
	tc, ok, err := s.tierStore.GetTierConfig(ctx, tier)
	if err != nil {
		return config.TierConfig{}, fmt.Errorf("%w: tier %s: %v", ErrTierConfigUnavailable, tier, err)
	}
	if !ok {
		return config.TierConfig{}, fmt.Errorf("%w: tier %s has no row in the tier store", ErrTierConfigUnavailable, tier)
	}
	return s.withStatementTimeoutFallback(tier, tc)
}

// The tier_configs table has no timeout column, so rows take the built-in tier's; a tenant never runs without one.
func (s *ProvisioningService) withStatementTimeoutFallback(tier domain.TierType, tc config.TierConfig) (config.TierConfig, error) {
	if tc.StatementTimeout != "" {
		return tc, nil
	}
	builtin, err := config.GetTierConfig(tier)
	if err != nil || builtin.StatementTimeout == "" {
		return config.TierConfig{}, fmt.Errorf("tier %q has no statement timeout in the store and no built-in default to fall back to", tier)
	}
	tc.StatementTimeout = builtin.StatementTimeout
	return tc, nil
}

// TierConfig is the exported form of tierConfig for readers outside this
// package (the capacity report), so every consumer of tier specs honours admin
// edits in the tier_configs table exactly as admission does.
func (s *ProvisioningService) TierConfig(ctx context.Context, tier domain.TierType) (config.TierConfig, error) {
	return s.tierConfig(ctx, tier)
}

// RestorePlan decides what a project restored from source is created with,
// the way Provision decides it for a new project: its organisation's current
// tier, that tier's size and limits, and the backups a new project of that
// tier gets.
func (s *ProvisioningService) RestorePlan(ctx context.Context, source *domain.DatabaseInstance) (RestorePlan, error) {
	tierType, err := s.orgTier(ctx, source.OrgID)
	if err != nil {
		return RestorePlan{}, err
	}
	tier, err := s.tierConfig(ctx, tierType)
	if err != nil {
		return RestorePlan{}, err
	}
	// The restored cluster gets the source's disk, which may have grown past
	// the plan's start; Config carries it so the cluster is rendered at it.
	if tier.StorageSize, err = restoreDisk(source, tier); err != nil {
		return RestorePlan{}, err
	}
	if tier, err = s.restoreCopies(ctx, source, tier); err != nil {
		return RestorePlan{}, err
	}
	if err := s.RequireNodeSpread(ctx, tierType, tier); err != nil {
		return RestorePlan{}, err
	}
	var req domain.ProvisioningRequest
	s.applyBackupDefaults(&req, tier)
	if err := s.requireBackupTarget(&req, tier); err != nil {
		return RestorePlan{}, err
	}
	if req.Backup != nil {
		// The target exists; the restore mints its own credentials from it.
		req.Backup.S3 = nil
	}
	return RestorePlan{Tier: tierType, Config: tier, Backup: req.Backup}, nil
}

// SetStorageClassPolicy sets which storage classes a request may name.
func (s *ProvisioningService) SetStorageClassPolicy(p config.StorageClassPolicy) {
	s.storageClasses = p
}

func (s *ProvisioningService) SetSelfHostedMode(enabled bool) {
	s.selfHostedMode = enabled
}

func (s *ProvisioningService) SetDockerClient(dc provisioner.DockerClient) {
	s.dockerClient = dc
}

// SetDefaultDeploymentMode sets the deployment mode written onto every
// new k8s/docker provision.
func (s *ProvisioningService) SetDefaultDeploymentMode(m domain.DeploymentMode) {
	s.defaultDeploymentMode = m
}

// SetCapacityHeadroom sets the % of node Allocatable held back as a safety
// buffer when planning provisions. Allocatable already excludes
// kube-reserved + system-reserved (kubelet does that); this is the extra
// cushion on top — for burst, monitoring growth, brief restart spikes.
// Pass 0 to plan against full Allocatable.
func (s *ProvisioningService) SetCapacityHeadroom(percent int) {
	s.capacityHeadroomPercent = percent
}

// SetLokiURL configures the Loki endpoint used by GetLogs. Empty string
// keeps the legacy kubectl-exec path (works in dev, hangs under load).
func (s *ProvisioningService) SetLokiURL(url string) {
	s.lokiURL = url
}

// ErrBackupDefaultsIncomplete refuses a backup target that is only partly
// configured, which would otherwise leave every project without backups.
var ErrBackupDefaultsIncomplete = errors.New("backup target is incomplete: access key id, secret access key, endpoint and bucket are all required")

// ErrBackupTargetNotConfigured refuses a project whose backups have nowhere to
// go: its tier requires them, or the request enables them.
var ErrBackupTargetNotConfigured = errors.New("backups are required but no backup target is configured")

// SetBackupCredentials wires what mints Kubernetes projects' backup
// credentials. Nil leaves Kubernetes projects with backups unprovisionable.
func (s *ProvisioningService) SetBackupCredentials(i *BackupCredentialIssuer) { s.backupCreds = i }

// BackupCredentials is the issuer restores and renewal share.
func (s *ProvisioningService) BackupCredentials() *BackupCredentialIssuer { return s.backupCreds }

// issueBackupCredentials swaps the platform store in a Kubernetes project's
// request for credentials confined to its own prefix, so the provisioner can
// only ever write those into the namespace. Docker projects are backed up by
// the platform process itself and keep the platform store.
func (s *ProvisioningService) issueBackupCredentials(ctx context.Context, req *domain.ProvisioningRequest, projectID string) error {
	if s.defaultDeploymentMode == domain.ModeDocker || req.Backup == nil || !req.Backup.Enabled || req.Backup.S3 == nil {
		return nil
	}
	if s.backupCreds == nil {
		return ErrBackupCredentialsNotConfigured
	}
	creds, err := s.backupCreds.ForNewProject(ctx, req.Backup.S3, projectID)
	if err != nil {
		return err
	}
	req.Backup.S3 = creds
	return nil
}

// ErrDocumentDBNotInstalled refuses a DocumentDB project on an installation
// that does not run the gateway plugin: its cluster would never start.
var ErrDocumentDBNotInstalled = errors.New("DocumentDB is not installed on this platform: ask the operator to enable it (chart value documentdb.enabled)")

// SetDocumentDBEnabled records whether this installation runs DocumentDB.
func (s *ProvisioningService) SetDocumentDBEnabled(enabled bool) { s.documentDBEnabled = enabled }

// DocumentDBEnabled reports whether this installation runs DocumentDB.
func (s *ProvisioningService) DocumentDBEnabled() bool { return s.documentDBEnabled }

// requireDocumentDBInstalled refuses a DocumentDB request before anything is
// created when the installation does not run DocumentDB.
func (s *ProvisioningService) requireDocumentDBInstalled(req domain.ProvisioningRequest) error {
	if req.DocumentDB && !s.documentDBEnabled {
		return ErrDocumentDBNotInstalled
	}
	return nil
}

// SetBackupDefaults wires the platform-wide CNPG backup target. No
// credentials means the platform has none; partial credentials are refused.
func (s *ProvisioningService) SetBackupDefaults(d *BackupDefaults) error {
	if d == nil || (d.AccessKeyID == "" && d.SecretAccessKey == "") {
		s.backupDefaults = nil
		return nil
	}
	if d.AccessKeyID == "" || d.SecretAccessKey == "" || d.Endpoint == "" || d.Bucket == "" {
		s.backupDefaults = nil
		return ErrBackupDefaultsIncomplete
	}
	settled := *d
	if settled.Region == "" {
		settled.Region = "auto"
	}
	if settled.Schedule == "" {
		settled.Schedule = defaultBackupSchedule
	}
	if settled.RetentionDays == 0 {
		settled.RetentionDays = defaultBackupRetentionDays
	}
	s.backupDefaults = &settled
	return nil
}

// CapacityHeadroom returns the configured % held back as a safety buffer.
// Exposed so the /api/capacity handler reports the same number it plans
// against, and so tests can assert the policy applied correctly.
func (s *ProvisioningService) CapacityHeadroom() int {
	return s.capacityHeadroomPercent
}

// SetOrgGuard makes new projects and added databases refuse a suspended owner's organisation.
func (s *ProvisioningService) SetOrgGuard(guard *orgguard.Guard) { s.orgGuard = guard }

func (s *ProvisioningService) Provision(ctx context.Context, req domain.ProvisioningRequest) (*domain.ProvisioningResponse, error) {
	if err := s.orgGuard.CheckOrg(ctx, req.OrgID); err != nil {
		return nil, err
	}
	if req.NoDatabase {
		return s.provisionWithoutDatabase(ctx, req)
	}
	admitted, err := s.admitProject(ctx, req)
	if err != nil {
		return nil, err
	}
	// The caller waits for the answer but does not own the build: a closed
	// connection must not cancel it half-way and leave a FAILED project
	// holding the organisation's slot.
	return admitted.build(context.WithoutCancel(ctx))
}

// ProvisionInBackground admits the project as Provision does and answers as
// soon as its row exists, PROVISIONING; the build then runs detached from the
// request, and its outcome — ACTIVE, or FAILED with the reason — is on the
// project's status. A build takes longer than a browser waits for one request.
func (s *ProvisioningService) ProvisionInBackground(ctx context.Context, req domain.ProvisioningRequest) (*domain.ProvisioningResponse, error) {
	if err := s.orgGuard.CheckOrg(ctx, req.OrgID); err != nil {
		return nil, err
	}
	if req.NoDatabase {
		return s.provisionWithoutDatabase(ctx, req)
	}
	admitted, err := s.admitProject(ctx, req)
	if err != nil {
		return nil, err
	}
	accepted := acceptedResponse(admitted.inst)
	buildCtx := context.WithoutCancel(ctx)
	s.startInBackground(func() {
		if _, err := admitted.build(buildCtx); err != nil {
			log.Printf("provisioning of %s did not finish: %v", accepted.ProjectID, err)
		}
	})
	return accepted, nil
}

// startInBackground runs an accepted build detached from its request. Nothing
// is left to catch a panic there, and it would take the whole control plane.
func (s *ProvisioningService) startInBackground(f func()) {
	guarded := func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("ERROR: background work panicked: %v\n%s", r, debug.Stack())
			}
		}()
		f()
	}
	if s.runInBackground != nil {
		s.runInBackground(guarded)
		return
	}
	go guarded()
}

// SetBackgroundRunner replaces how accepted builds are started (tests).
func (s *ProvisioningService) SetBackgroundRunner(run func(func())) { s.runInBackground = run }

// admittedProject is a project whose row exists and whose database is still to be built.
type admittedProject struct {
	svc   *ProvisioningService
	start time.Time
	inst  *domain.DatabaseInstance
	req   domain.ProvisioningRequest
	prov  provisioner.DatabaseProvisioner
	tier  config.TierConfig
	fail  provisionFailureHandler
	opts  RegistrationOptions
}

func (a *admittedProject) build(ctx context.Context) (*domain.ProvisioningResponse, error) {
	return a.svc.buildDatabase(ctx, a)
}

// admitProject validates the request and creates the project's row, which is
// what admits it to the organisation, before any cluster resource exists.
func (s *ProvisioningService) admitProject(ctx context.Context, req domain.ProvisioningRequest) (*admittedProject, error) {
	// Pass req by pointer so prepareProvisioning's defaults (e.g. R2
	// backup config injected when req.Backup is nil) propagate to the
	// downstream prov.Provision call. Otherwise the mutated copy is
	// scoped to the helper and the cluster comes up without backup.
	start := time.Now()
	inst, prov, tier, err := s.prepareProvisioning(ctx, &req)
	if err != nil {
		metrics.ObserveProvision(start, err)
		return nil, err
	}

	// From this point on, req.ProjectName is replaced with the generated opaque
	// ref so the provisioner and all downstream callers use the K8s-safe ID.
	// The user's display name is preserved on inst.ProjectName.
	req.ProjectName = inst.ProjectID

	if err := s.createProjectRow(ctx, inst, inst.Tier); err != nil {
		return nil, err
	}
	return &admittedProject{svc: s, start: start, inst: inst, req: req, prov: prov, tier: tier,
		fail: s.handleProvisionFailure}, nil
}

// acceptedResponse is the project as it stands when its build is accepted.
func acceptedResponse(inst *domain.DatabaseInstance) *domain.ProvisioningResponse {
	return &domain.ProvisioningResponse{
		ProjectID:    inst.ProjectID,
		ProjectName:  inst.ProjectName,
		Status:       inst.Status,
		CurrentStage: inst.CurrentStage,
		Namespace:    inst.Namespace,
		CreatedAt:    inst.CreatedAt,
	}
}

// provisionFailureHandler records a failed database build on the row and
// answers the caller. Creating a project and adding a database to one differ
// only in what the row becomes afterwards.
type provisionFailureHandler func(ctx context.Context, inst *domain.DatabaseInstance, req domain.ProvisioningRequest,
	err error, pc *provisioner.ProvisionContext) *domain.ProvisioningResponse

// buildDatabase runs the provisioning pipeline for a project whose row is
// already written: the cluster, then registration. It is the one path a
// database comes into being by, whether with its project or added later.
func (s *ProvisioningService) buildDatabase(ctx context.Context, admitted *admittedProject) (resp *domain.ProvisioningResponse, err error) {
	start, inst, req, prov := admitted.start, admitted.inst, admitted.req, admitted.prov
	tier, opts := admitted.tier, admitted.opts
	// Before the clock: a first pull takes as long as the network does.
	if err := s.prepareBuildImages(ctx, prov, req); err != nil {
		metrics.ObserveProvision(start, err)
		pulling := provisioner.NewProvisionContext(nil, nil)
		pulling.SetStage(domain.StageContainerCreation)
		pulling.SetStep("pull image")
		return admitted.fail(ctx, inst, req, pulling.Fail(err), pulling), nil
	}
	// Nothing below the provisioner has a timeout of its own: an exec whose
	// commit waits on dead standbys would hold the row PROVISIONING for good.
	limit := s.buildLimit()
	deadline := fmt.Errorf("the database build did not finish within %s", limit)
	ctx, stopClock := context.WithTimeoutCause(ctx, limit, deadline)
	defer stopClock()
	// A teardown that claims the project mid-build owns it from that moment.
	// The pipeline must stop rather than keep creating resources the
	// teardown has already looked for and not found: it cancels the
	// provision context, and the provisioner's next call to the cluster
	// returns. Stage and step persistence is where the pipeline learns this,
	// because the store refuses those writes once the door is closed.
	ctx, abort := context.WithCancelCause(ctx)
	defer abort(nil)
	persist := func() {
		if err := s.store.Update(inst); err != nil {
			if isProjectGone(err) {
				log.Printf("provisioning of %s stops: %v", inst.ProjectID, err)
				abort(err)
				return
			}
			log.Printf(warnPersistFmt, err)
		}
	}
	pc := provisioner.NewProvisionContext(
		func(stage domain.ProvisioningStage) {
			inst.CurrentStage = stage
			inst.UpdatedAt = &domain.FlexTime{Time: time.Now()}
			persist()
		},
		func(step string) {
			inst.CurrentStep = step
			persist()
		},
	)
	// The handler's cleanups detach for themselves, so the finished ctx is fine.
	fail := func(ctx context.Context, inst *domain.DatabaseInstance, req domain.ProvisioningRequest,
		failure error, pc *provisioner.ProvisionContext) *domain.ProvisioningResponse {
		if errors.Is(context.Cause(ctx), deadline) {
			failure = pc.Fail(deadline)
		}
		return admitted.fail(ctx, inst, req, failure, pc)
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("ERROR: database build of %s panicked: %v\n%s", inst.ProjectID, r, debug.Stack())
			metrics.ObserveProvision(start, errBuildPanicked)
			resp, err = fail(ctx, inst, req, errBuildPanicked, pc), nil
		}
	}()

	var result *provisioner.ProvisioningResult
	var provErr error
	if rbProv, ok := prov.(provisioner.RollbackAware); ok {
		result, provErr = rbProv.ProvisionWithRollback(ctx, req, tier, pc)
	} else {
		// No rollback of its own: what it started is removed the way a delete
		// removes it, under the namespace the row holds by then.
		pc.RegisterCleanup(removeFailedBuildCleanup(inst.ProjectID), func(cleanupCtx context.Context) error {
			return prov.Deprovision(cleanupCtx, inst.Namespace, inst.ProjectID)
		})
		result, provErr = prov.Provision(ctx, req, tier, pc.SetStage)
	}
	// A cancelled context outranks whatever the provisioner reported: the
	// project stopped being ours to build, so nothing it produced may be
	// registered. The failure handler runs the compensations.
	if cause := context.Cause(ctx); cause != nil && isProjectGone(cause) {
		metrics.ObserveProvision(start, cause)
		return fail(ctx, inst, req, cause, pc), nil
	}
	if provErr != nil {
		metrics.ObserveProvision(start, provErr)
		return fail(ctx, inst, req, provErr, pc), nil
	}

	resp, err = s.finalizeProvisioning(ctx, inst, req, result, pc, fail, opts)
	metrics.ObserveProvision(start, err)
	return resp, err
}

// defaultBuildTimeout bounds one database build. It sits above the longest pod
// wait (11 minutes on a paid tier) and below storage.StaleBuildAfter, so a hung
// build ends itself before a delete may take its row for abandoned. An image pull
// runs ahead of this clock and can outlast that rule; a delete that takes the row
// then stops the build at its next stage.
const defaultBuildTimeout = 20 * time.Minute

// defaultImagePullTimeout bounds fetching a build's images, which runs ahead of
// the build's own clock.
const defaultImagePullTimeout = time.Hour

func (s *ProvisioningService) prepareBuildImages(ctx context.Context, prov provisioner.DatabaseProvisioner, req domain.ProvisioningRequest) error {
	preparer, ok := prov.(provisioner.ImagePreparer)
	if !ok {
		return nil
	}
	limit := s.imagePullTimeout
	if limit <= 0 {
		limit = defaultImagePullTimeout
	}
	pullCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if err := preparer.PrepareImages(pullCtx, req); err != nil {
		return fmt.Errorf("pull the database's images: %w", err)
	}
	return nil
}

// errBuildPanicked is what a project records when its build panicked; the panic
// itself goes to the log only.
var errBuildPanicked = errors.New("the database build stopped on an internal error")

func (s *ProvisioningService) buildLimit() time.Duration {
	if s.buildTimeout > 0 {
		return s.buildTimeout
	}
	return defaultBuildTimeout
}

// prepareProvisioning validates the request and creates the initial instance record.
func (s *ProvisioningService) prepareProvisioning(ctx context.Context, req *domain.ProvisioningRequest) (*domain.DatabaseInstance, provisioner.DatabaseProvisioner, config.TierConfig, error) {
	if err := validateProvisioningRequest(*req); err != nil {
		return nil, nil, config.TierConfig{}, err
	}
	// An engine this platform does not create (MySQL with its feature off)
	// is refused before any row, credential or capacity is touched.
	if !s.creates(req.DBType) {
		return nil, nil, config.TierConfig{}, fmt.Errorf("unsupported database type: %s", req.DBType)
	}
	if err := s.requireDocumentDBInstalled(*req); err != nil {
		return nil, nil, config.TierConfig{}, err
	}
	tierType, err := s.orgTier(ctx, req.OrgID)
	if err != nil {
		return nil, nil, config.TierConfig{}, err
	}
	tier, err := s.databaseTier(ctx, req, tierType)
	if err != nil {
		return nil, nil, config.TierConfig{}, err
	}

	projectRef, err := s.generateUniqueProjectRef()
	if err != nil {
		return nil, nil, config.TierConfig{}, err
	}

	// The organisation's limit is answered before anything about the cluster
	// is looked at, so a caller who has used up their projects is told that
	// rather than about capacity they are not asking for. The slot is still
	// taken atomically at insert time; this only fixes which refusal wins.
	if err := s.EnsureOrgProjectCapacity(ctx, req.OrgID, tierType); err != nil {
		return nil, nil, config.TierConfig{}, err
	}

	prov, major, err := s.admitDatabase(ctx, req, tierType, tier, projectRef)
	if err != nil {
		return nil, nil, config.TierConfig{}, err
	}

	now := &domain.FlexTime{Time: time.Now()}
	namespace := fmt.Sprintf("%s-%s", req.OrgID, projectRef)
	inst := &domain.DatabaseInstance{
		ProjectID:      projectRef,
		Infra:          domain.NewInfraNames(projectRef),
		ProjectName:    req.ProjectName,
		OrgID:          req.OrgID,
		OwnerID:        req.OwnerID,
		Tier:           tierType,
		DeploymentMode: s.deploymentMode(),
		Namespace:      namespace,
		Status:         "PROVISIONING",
		CurrentStage:   domain.StageValidating,
		CreatedAt:      now,
	}
	applyDatabaseChoices(inst, *req, tier, major)
	return inst, prov, tier, nil
}

// deploymentMode is the mode new projects are created in.
func (s *ProvisioningService) deploymentMode() domain.DeploymentMode {
	if s.defaultDeploymentMode == "" {
		return domain.ModeK8s
	}
	return s.defaultDeploymentMode
}

// databaseTier resolves the storage class and the plan a new database is
// sized from, and checks the requested settings fit that plan.
func (s *ProvisioningService) databaseTier(ctx context.Context, req *domain.ProvisioningRequest, tierType domain.TierType) (config.TierConfig, error) {
	if req.Backup != nil && req.Backup.S3 != nil {
		return config.TierConfig{}, ErrBackupStoreChosenByPlatform
	}
	storageClass, err := s.storageClasses.Resolve(req.StorageClass)
	if err != nil {
		return config.TierConfig{}, err
	}
	req.StorageClass = storageClass
	tier, err := s.tierConfig(ctx, tierType)
	if err != nil {
		return config.TierConfig{}, err
	}
	if tier, err = s.sizeByCopies(ctx, req, tier); err != nil {
		return config.TierConfig{}, err
	}
	if req.DBType == domain.MySQL {
		return config.MySQLPlan(tier)
	}
	req.Parameters = config.NormalizeTenantParameters(req.Parameters)
	if err := config.ValidateTenantParameters(req.Parameters, tier); err != nil {
		return config.TierConfig{}, err
	}
	return tier, nil
}

// admitDatabase settles the backups a new database gets and refuses one the
// cluster cannot place, then picks its provisioner and major. Creating a
// project and adding a database to one are admitted by the same rules.
func (s *ProvisioningService) admitDatabase(ctx context.Context, req *domain.ProvisioningRequest, tierType domain.TierType,
	tier config.TierConfig, projectRef string) (provisioner.DatabaseProvisioner, string, error) {
	admit := s.admitBackups
	if req.DBType == domain.MySQL {
		admit = s.admitMySQLBackups
	}
	if err := admit(ctx, req, tierType, tier, projectRef); err != nil {
		return nil, "", err
	}

	if err := s.RequireNodeSpread(ctx, tierType, tier); err != nil {
		return nil, "", err
	}
	if err := s.RequireStorageForDatabase(ctx, tier.Instances, tier.StorageSize); err != nil {
		return nil, "", err
	}
	if s.k8sClient != nil {
		if err := s.checkClusterCapacity(tier, req.DocumentDB && s.documentDBRealtimeOn(ctx)); err != nil {
			return nil, "", err
		}
	}

	prov, ok := s.factory.Get(req.DBType)
	if !ok || !s.creates(req.DBType) {
		return nil, "", fmt.Errorf("unsupported database type: %s", req.DBType)
	}

	if req.DBType == domain.MySQL {
		return prov, mysqlVersionOf(*req), nil
	}
	// Recorded, not recomputed later: the image a project runs is chosen from
	// this major once, and restore has to land the data back on the same one.
	major, err := canonicalPostgresMajor(req.PostgresVersion)
	if err != nil {
		return nil, "", err
	}
	return prov, major, nil
}

// admitBackups settles the backups a new Postgres database gets.
func (s *ProvisioningService) admitBackups(ctx context.Context, req *domain.ProvisioningRequest, tierType domain.TierType,
	tier config.TierConfig, projectRef string) error {
	s.applyBackupDefaults(req, tier)
	if err := s.enforceBackupTierPolicy(req, tierType, tier); err != nil {
		return err
	}
	if err := s.settleBackupSchedule(req); err != nil {
		return err
	}
	if err := s.requireBackupTarget(req, tier); err != nil {
		return err
	}
	return s.issueBackupCredentials(ctx, req, projectRef)
}

// applyDatabaseChoices stamps what the database is created with onto the row;
// version is the Postgres major or the MySQL version, by engine.
func applyDatabaseChoices(inst *domain.DatabaseInstance, req domain.ProvisioningRequest, tier config.TierConfig, version string) {
	inst.DBType = req.DBType
	if req.DBType == domain.MySQL {
		inst.MySQLVersion = version
	} else {
		inst.PostgresVersion = version
	}
	// Recorded here and nowhere else. The cluster's preloaded libraries
	// are fixed when it is provisioned, so the choice cannot be revisited
	// later and the store leaves the column out of every UPDATE to keep
	// it that way (EXC-409). The major has already been checked capable.
	inst.DocumentDB = req.DocumentDB
	inst.StorageClass = req.StorageClass
	inst.StorageSize = tier.StorageSize
	copies := tier.Instances
	inst.Copies = &copies
	inst.Parameters = maps.Clone(req.Parameters)
	if req.Backup != nil {
		inst.BackupEnabled = boolPtr(req.Backup.Enabled)
		inst.BackupSchedule = req.Backup.Schedule
		inst.BackupRetentionDays = intPtr(req.Backup.Retention)
	}
}

// generateUniqueProjectRef returns a project id no registered project holds.
func (s *ProvisioningService) generateUniqueProjectRef() (string, error) {
	return allocateProjectID(s.store)
}

// applyBackupDefaults injects platform-wide backup defaults when the request has no backup config.
func (s *ProvisioningService) applyBackupDefaults(req *domain.ProvisioningRequest, tier config.TierConfig) {
	if req.Backup != nil || s.backupDefaults == nil || !tier.BackupEnabled {
		return
	}
	req.Backup = &domain.BackupSettings{
		Enabled:   true,
		Schedule:  s.backupDefaults.Schedule,
		Retention: s.backupDefaults.RetentionDays,
		S3: &domain.S3Credentials{
			AccessKeyID:     s.backupDefaults.AccessKeyID,
			SecretAccessKey: s.backupDefaults.SecretAccessKey,
			Bucket:          s.backupDefaults.Bucket,
			Region:          s.backupDefaults.Region,
			Endpoint:        s.backupDefaults.Endpoint,
		},
	}
}

// requireBackupTarget gives a project that must be backed up the platform's
// backup target, and refuses it when there is none: its tier requires
// backups and the request left them unsaid, or the request enabled them
// without naming a target.
func (s *ProvisioningService) requireBackupTarget(req *domain.ProvisioningRequest, tier config.TierConfig) error {
	if req.Backup == nil && tier.BackupEnabled {
		req.Backup = &domain.BackupSettings{Enabled: true, Schedule: defaultBackupSchedule, Retention: defaultBackupRetentionDays}
	}
	if req.Backup == nil || !req.Backup.Enabled || req.Backup.S3 != nil {
		return nil
	}
	target, ok := s.BackupStorage()
	if !ok {
		return ErrBackupTargetNotConfigured
	}
	req.Backup.S3 = target
	return nil
}

const (
	defaultBackupSchedule      = "0 2 * * *"
	defaultBackupRetentionDays = 7
)

// BackupStorage resolves the object store new backups are written to, in
// the same order Provision applies it: platform defaults first (they fill
// req.Backup.S3 before the vault lookup runs), then vault backup/s3. The
// restore adapter reads through this so it can never target a different
// store than the one the backup landed in.
func (s *ProvisioningService) BackupStorage() (*domain.S3Credentials, bool) {
	if d := s.backupDefaults; d != nil {
		return &domain.S3Credentials{
			AccessKeyID:     d.AccessKeyID,
			SecretAccessKey: d.SecretAccessKey,
			Bucket:          d.Bucket,
			Region:          d.Region,
			Endpoint:        d.Endpoint,
		}, true
	}
	return s.vaultBackupStorage()
}

// vaultBackupStorage reads vault backup/s3 when the vault is wired and
// unsealed. An entry missing any of its credentials, endpoint or bucket is
// not a target.
func (s *ProvisioningService) vaultBackupStorage() (*domain.S3Credentials, bool) {
	if s.vault == nil || s.vault.Sealed() {
		return nil, false
	}
	s3Creds, err := s.vault.Get("backup/s3")
	if err != nil || s3Creds == nil {
		return nil, false
	}
	target := &domain.S3Credentials{
		AccessKeyID:     s3Creds["accessKeyId"],
		SecretAccessKey: s3Creds["secretAccessKey"],
		Bucket:          s3Creds["bucket"],
		Region:          s3Creds["region"],
		Endpoint:        s3Creds["endpoint"],
	}
	if target.AccessKeyID == "" || target.SecretAccessKey == "" || target.Bucket == "" || target.Endpoint == "" {
		return nil, false
	}
	return target, true
}

// settleBackupSchedule gives an enabled backup that names no schedule the
// platform's, and refuses one CloudNativePG would not run as written. A
// Docker project's backups are scheduled by the platform itself, so an empty
// schedule is left empty there.
func (s *ProvisioningService) settleBackupSchedule(req *domain.ProvisioningRequest) error {
	if req.Backup == nil || !req.Backup.Enabled {
		return nil
	}
	if req.Backup.Schedule == "" && s.backupDefaults != nil {
		req.Backup.Schedule = s.backupDefaults.Schedule
	}
	if req.Backup.Schedule == "" && s.defaultDeploymentMode == domain.ModeDocker {
		req.Backup.Schedule = defaultBackupSchedule
	}
	return k8s.ValidateBackupSchedule(req.Backup.Schedule)
}

// enforceBackupTierPolicy rejects backup requests on tiers that do not support backup.
func (s *ProvisioningService) enforceBackupTierPolicy(req *domain.ProvisioningRequest, tierType domain.TierType, tier config.TierConfig) error {
	if req.Backup != nil && req.Backup.Enabled && !tier.BackupEnabled && !s.selfHostedMode {
		return fmt.Errorf("backups are not available on %s tier", tierType)
	}
	return nil
}

// handleProvisionFailure captures the failing stage/step, runs all registered
// compensation actions in LIFO order, persists the rollback log, and returns a
// failure response. Cleanup errors are captured per-action but never stop the
// rollback or return an error — the DB row surfaces the partial state.
func (s *ProvisioningService) handleProvisionFailure(
	ctx context.Context,
	inst *domain.DatabaseInstance,
	req domain.ProvisioningRequest,
	err error,
	pc *provisioner.ProvisionContext,
) *domain.ProvisioningResponse {
	s.recordProvisionFailure(ctx, inst, req, err, pc)
	inst.Status = "FAILED"
	inst.CurrentStage = domain.StageFailed
	return s.saveProvisionFailure(inst)
}

// recordProvisionFailure captures the failing stage and step and runs every
// registered compensation, newest first, keeping the log on the row.
func (s *ProvisioningService) recordProvisionFailure(
	ctx context.Context,
	inst *domain.DatabaseInstance,
	req domain.ProvisioningRequest,
	err error,
	pc *provisioner.ProvisionContext,
) {
	var se *provisioner.StageError
	if errors.As(err, &se) {
		inst.FailureStage = se.Stage
		inst.FailureStep = se.Step
		if unwrapped := errors.Unwrap(err); unwrapped != nil {
			inst.FailureReason = unwrapped.Error()
		} else {
			inst.FailureReason = err.Error()
		}
	} else {
		inst.FailureStage = pc.Stage()
		inst.FailureStep = pc.Step()
		inst.FailureReason = err.Error()
	}

	log.Printf("Provisioning failed for %s at stage %s (%s): %v — running %d cleanup(s)",
		req.ProjectName, inst.FailureStage, inst.FailureStep, inst.FailureReason, pc.CleanupCount())

	results := provisioner.ScopeCleanupResults(pc.Rollback(ctx), inst.FailureReason)
	if logJSON, jerr := json.Marshal(results); jerr == nil {
		inst.RollbackLog = string(logJSON)
	} else {
		log.Printf("WARN: marshal rollback log: %v", jerr)
	}
	for _, result := range results {
		if !result.OK {
			log.Printf("ERROR: rollback of %s: %s failed: %s", req.ProjectName, result.Name, result.Error)
		}
	}
}

// saveProvisionFailure persists the failed row and answers with it.
func (s *ProvisioningService) saveProvisionFailure(inst *domain.DatabaseInstance) *domain.ProvisioningResponse {
	if saveErr := s.store.Update(inst); saveErr != nil {
		// A refusal here is the expected outcome when a teardown claimed the
		// project: the row is its to write now, and the compensations above
		// have already undone what this pipeline built. Nothing else to do.
		log.Printf(warnPersistFmt, saveErr)
	}

	return &domain.ProvisioningResponse{
		ProjectID:     inst.ProjectID,
		ProjectName:   inst.ProjectName,
		Status:        inst.Status,
		CurrentStage:  inst.CurrentStage,
		NoDatabase:    inst.NoDatabase,
		Namespace:     inst.Namespace,
		FailureReason: inst.FailureReason,
		FailureStage:  inst.FailureStage,
		FailureStep:   inst.FailureStep,
		RollbackLog:   inst.RollbackLog,
		CreatedAt:     inst.CreatedAt,
	}
}

// finalizeProvisioning stamps the provisioner's connection details onto the
// instance and hands it to the shared registration path — the same one a
// restore ends with.
func (s *ProvisioningService) finalizeProvisioning(ctx context.Context, inst *domain.DatabaseInstance, req domain.ProvisioningRequest,
	result *provisioner.ProvisioningResult, pc *provisioner.ProvisionContext, fail provisionFailureHandler, opts RegistrationOptions) (*domain.ProvisioningResponse, error) {
	applyProvisioningResult(inst, req, result)
	if err := s.applyChosenOwnerPassword(ctx, inst, req, pc); err != nil {
		return fail(ctx, inst, req, err, pc), nil
	}

	opts.Context = pc
	opts.RowAlreadyCreated = true
	if err := s.RegisterProject(ctx, inst, opts); err != nil {
		return fail(ctx, inst, req, err, pc), nil
	}

	return &domain.ProvisioningResponse{
		ProjectID:    inst.ProjectID,
		ProjectName:  inst.ProjectName,
		Status:       inst.Status,
		CurrentStage: inst.CurrentStage,
		Namespace:    inst.Namespace,
		Host:         inst.Host,
		Port:         inst.Port,
		DatabaseName: inst.DatabaseName,
		CreatedAt:    inst.CreatedAt,
	}, nil
}

// applyChosenOwnerPassword gives the owner the password the create request
// carries (EXC-759): the one the customer chose, or the one generated so it
// could be shown once. A MySQL owner is created with it by registration; a
// Postgres owner is told it now, before registration files it in the vault.
func (s *ProvisioningService) applyChosenOwnerPassword(ctx context.Context, inst *domain.DatabaseInstance,
	req domain.ProvisioningRequest, pc *provisioner.ProvisionContext) error {
	if req.OwnerPassword == "" {
		return nil
	}
	if req.DBType != domain.MySQL {
		pc.SetStage(domain.StageRoleCreation)
		pc.SetStep("set the owner password")
		if err := s.alterRolePassword(ctx, inst, inst.Username, req.OwnerPassword); err != nil {
			return pc.Fail(fmt.Errorf("set the owner password: %w", err))
		}
	}
	if err := s.syncClusterOwnerSecret(ctx, inst, inst.Username, req.OwnerPassword); err != nil {
		return pc.Fail(err)
	}
	inst.Password = req.OwnerPassword
	return nil
}

// applyProvisioningResult copies the provisioner's output onto the instance.
// The Docker provisioner returns the container id in result.Namespace, which
// must overwrite the K8s-style namespace so deprovision and role creation
// reach the right target.
func applyProvisioningResult(inst *domain.DatabaseInstance, req domain.ProvisioningRequest, result *provisioner.ProvisioningResult) {
	port := result.Port
	inst.Host = result.Host
	inst.ReadOnlyHost = result.ReadOnlyHost
	inst.Port = &port
	inst.DatabaseName = result.DatabaseName
	inst.Username = result.Username
	inst.Password = result.Password
	inst.SSLMode = result.SSLMode
	if result.Namespace != "" {
		inst.Namespace = result.Namespace
	}
	if req.DBType == domain.MySQL {
		// MOCO's metrics are scraped through its PodMonitors, not this field.
		return
	}
	inst.MetricsEndpoint = fmt.Sprintf("http://%s.%s.svc.cluster.local:9187/metrics", inst.Infra.PostgresPrimaryPod(), inst.Namespace)
}

var (
	// ErrProjectNotFound is returned when the project row does not exist.
	ErrProjectNotFound = errors.New("project not found")
	// ErrBackupPurgeNotConfigured is returned when a caller asks to delete
	// backups but no purger is wired; nothing is deprovisioned in that case.
	ErrBackupPurgeNotConfigured = errors.New("backup purge is not configured on this platform")
	// ErrBackupsNotPendingDelete guards the retry endpoint: only a row left
	// in BACKUPS_PENDING_DELETE by a deprovision may have its backups purged.
	ErrBackupsNotPendingDelete = errors.New("project is not pending backup deletion; deprovision it with confirmDeleteBackups first")
	// ErrDeletionProtected is returned when the project opted out of being
	// deleted. Nothing is torn down.
	ErrDeletionProtected = errors.New("deletion protection is enabled")
	// ErrProjectDeleting is returned when a project under teardown is asked
	// to serve as a live project.
	ErrProjectDeleting = errors.New("project is being deleted")

	// ErrProjectRestoring is returned when a project's restore has not been
	// confirmed. Its row carries credentials, but nothing has proved the
	// recovered database answers, so they must not be handed out.
	ErrProjectRestoring = errors.New("project is being restored")
)

// isProjectGone reports whether an error means the project stopped being the
// caller's to work on — a teardown claimed it, or its record is already gone.
// Every in-flight pipeline treats it as a stop signal.
func isProjectGone(err error) bool {
	return errors.Is(err, storage.ErrProjectDeleting) || errors.Is(err, storage.ErrProjectNotFound)
}

// DeprovisionOptions tunes what Deprovision removes beyond the project.
type DeprovisionOptions struct {
	// DeleteBackups purges the project's backup objects once its resources
	// are gone. nil means the caller expressed no preference — a retry then
	// inherits whatever the running deletion recorded, so a bare retry can
	// never drop a purge someone already confirmed. A caller that explicitly
	// asks to keep backups over a confirmed purge is refused.
	DeleteBackups *bool
	// dueAt, set only by the deletion sweep, makes the teardown proceed only
	// if the row it re-reads under the lease is still due at that time.
	dueAt *time.Time
}

// DeleteBackupsOption builds the explicit form of the option.
func DeleteBackupsOption(delete bool) *bool { return &delete }

// ProjectObjectPurger clears everything a project stored in the object store.
// storagesvc.Service implements it.
type ProjectObjectPurger interface {
	PurgeProjectObjects(ctx context.Context, projectID string) (int, error)
}

// ProjectAppPurger removes every app a project holds from the platform store.
type ProjectAppPurger interface {
	PurgeProjectApps(projectID string) (int, error)
}

// ProjectS3KeyPurger revokes every S3 access key a project holds (EXC-630).
type ProjectS3KeyPurger interface {
	PurgeProject(ctx context.Context, projectID string) (int, error)
}

// ProjectSitePurger removes every site a project holds, Worker first (EXC-353).
type ProjectSitePurger interface {
	PurgeProjectSites(ctx context.Context, projectID string) (int, error)
}

// checkDeletable runs before the first claim only: once a teardown owns the
// row the decision to delete has been made and recorded, and a protection
// flag set meanwhile must not strand it half torn down.
func (s *ProvisioningService) checkDeletable(projectID string, opts DeprovisionOptions) error {
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return fmt.Errorf("%w: %s", ErrProjectNotFound, projectID)
	}
	if !domain.IsDeletionStatus(inst.Status) && inst.DeletionProtection != nil && *inst.DeletionProtection {
		return fmt.Errorf("%w for %s", ErrDeletionProtected, projectID)
	}
	if opts.DeleteBackups != nil && *opts.DeleteBackups && s.backupPurger == nil {
		return ErrBackupPurgeNotConfigured
	}
	return s.refuseSourceWithReplicas(projectID)
}

// recheckUnderLease re-reads the row once the lease is held: a cancel that
// won the race has turned protection back on, and a sweep that listed the
// project earlier may find it no longer due.
func (s *ProvisioningService) recheckUnderLease(projectID string, opts DeprovisionOptions) (*domain.DatabaseInstance, error) {
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return nil, fmt.Errorf("%w: %s", ErrProjectNotFound, projectID)
	}
	if !domain.IsDeletionStatus(inst.Status) && isProtected(inst) {
		return nil, fmt.Errorf("%w for %s", ErrDeletionProtected, projectID)
	}
	if opts.dueAt != nil && !deletionDue(inst, *opts.dueAt) {
		return nil, fmt.Errorf("%w: %s", ErrDeletionNotDue, projectID)
	}
	return inst, nil
}

// SetSitePurger wires the removal of a deleted project's sites.
func (s *ProvisioningService) SetSitePurger(p ProjectSitePurger) { s.sitePurger = p }

func (s *ProvisioningService) purgeProjectSites(ctx context.Context, inst *domain.DatabaseInstance) error {
	removed, err := s.sitePurger.PurgeProjectSites(ctx, inst.ProjectID)
	if err != nil {
		return err
	}
	log.Printf("site purge for %s removed %d sites", inst.ProjectID, removed)
	return nil
}

// SetS3KeyPurger wires the revocation of a deleted project's S3 access keys.
func (s *ProvisioningService) SetS3KeyPurger(p ProjectS3KeyPurger) { s.s3KeyPurger = p }

func (s *ProvisioningService) purgeProjectS3Keys(ctx context.Context, inst *domain.DatabaseInstance) error {
	removed, err := s.s3KeyPurger.PurgeProject(ctx, inst.ProjectID)
	if err != nil {
		return err
	}
	log.Printf("s3 key purge for %s revoked %d keys", inst.ProjectID, removed)
	return nil
}

// SetAppPurger wires the removal of a deleted project's apps.
func (s *ProvisioningService) SetAppPurger(p ProjectAppPurger) { s.appPurger = p }

func (s *ProvisioningService) purgeProjectApps(_ context.Context, inst *domain.DatabaseInstance) error {
	removed, err := s.appPurger.PurgeProjectApps(inst.ProjectID)
	if err != nil {
		return err
	}
	log.Printf("app purge for %s removed %d apps", inst.ProjectID, removed)
	return nil
}

// SetObjectPurger wires the purge of a project's stored files. Leave it unset
// when no object store is configured.
func (s *ProvisioningService) SetObjectPurger(p ProjectObjectPurger) { s.objectPurger = p }

// SetPublicEndpointReconciler wires the public database endpoint into the
// teardown. Leave it unset when the platform offers no public endpoints.
func (s *ProvisioningService) SetPublicEndpointReconciler(r PublicEndpointReconciler) {
	s.endpoints = r
}

// SetBackupPurger wires the object-store purge used when a deprovision asks
// for its backups to be deleted.
func (s *ProvisioningService) SetBackupPurger(p *BackupPurger) { s.backupPurger = p }

// Deprovision removes the project and keeps its backups.
func (s *ProvisioningService) Deprovision(ctx context.Context, projectID string) error {
	return s.DeprovisionWithOptions(ctx, projectID, DeprovisionOptions{})
}

// deletionStep is one unit of teardown. The steps run in order and each one
// is idempotent, so a retried DELETE re-runs the list from the top and
// resources an earlier attempt already removed count as done.
type deletionStep struct {
	name string
	run  func(context.Context, *domain.DatabaseInstance) error
}

// DeprovisionWithOptions tears the project down as a state machine on the
// instance row: the row moves to DELETING, every cleanup step must be
// observed complete, and only then is the row removed. A step that fails or
// times out leaves the row in DELETING carrying the failing step and why, and
// returns the error — the caller must never be told a project was deleted
// when live resources or credentials survive it.
//
// The one exception is the backup purge, which keeps its own retry marker
// (BACKUPS_PENDING_DELETE, retried via PurgeBackups) because by then the
// project's resources really are gone; it still reports the failure.
func (s *ProvisioningService) DeprovisionWithOptions(ctx context.Context, projectID string, opts DeprovisionOptions) error {
	teardown, err := s.beginDeprovision(ctx, projectID, opts)
	if err != nil {
		return err
	}
	return teardown()
}

// DeprovisionInBackground claims the project and records DELETING as
// DeprovisionWithOptions does, then runs the teardown detached from the
// request: waiting out a namespace outlasts what the edge waits for one
// request. The outcome is on the project: the row gone, or DELETING with the
// failing step.
func (s *ProvisioningService) DeprovisionInBackground(ctx context.Context, projectID string, opts DeprovisionOptions) error {
	teardown, err := s.beginDeprovision(ctx, projectID, opts)
	if err != nil {
		return err
	}
	s.startInBackground(func() {
		if err := teardown(); err != nil {
			log.Printf("deletion of %s did not finish: %v", projectID, err)
		}
	})
	return nil
}

// beginDeprovision takes the lease and records DELETING. The returned
// teardown runs the steps and releases the lease. It does not depend on the
// caller staying connected: a teardown cut short leaves the row in DELETING.
func (s *ProvisioningService) beginDeprovision(ctx context.Context, projectID string, opts DeprovisionOptions) (func() error, error) {
	if err := s.checkDeletable(projectID, opts); err != nil {
		return nil, err
	}

	// DELETE takes the same per-project lease as pause and resume. A delete
	// that arrives mid-pause is told the project is busy and retried, which
	// is what DELETE already does against a PROVISIONING project — and far
	// better than preempting a shutdown halfway through. The lease cannot
	// hold it off indefinitely: every lifecycle operation is bounded by its
	// own timeout and releases on every path, including a panic.
	ctx = context.WithoutCancel(ctx)
	release, claimed, err := s.claimer().Claim(ctx, projectID, OperationDeletion)
	if err != nil {
		return nil, fmt.Errorf("claim project for deletion: %w", err)
	}
	if !claimed {
		// The holder may be a pause or a resume, and for an advisory lease
		// we cannot tell which. Saying "a deletion is already running" was a
		// guess, and usually a wrong one.
		return nil, fmt.Errorf("%w (%s)", ErrProjectOperationRunning, projectID)
	}
	inst, deleteBackups, err := s.claimDeletion(projectID, opts)
	if err != nil {
		release()
		return nil, err
	}
	return func() error {
		defer release()
		for _, step := range s.deletionSteps(deleteBackups) {
			if err := step.run(ctx, inst); err != nil {
				return s.recordDeletionFailure(inst, step.name, err)
			}
		}
		return nil
	}, nil
}

// claimDeletion moves the row to DELETING under the lease and returns the
// claimed row.
func (s *ProvisioningService) claimDeletion(projectID string, opts DeprovisionOptions) (*domain.DatabaseInstance, bool, error) {
	inst, err := s.recheckUnderLease(projectID, opts)
	if err != nil {
		return nil, false, err
	}
	deleteBackups, err := s.store.BeginDeletion(projectID, opts.DeleteBackups)
	if err != nil {
		return nil, false, err
	}
	for _, observer := range s.deletionObservers {
		observer.ProjectDeleting(projectID)
	}
	if deleteBackups && s.backupPurger == nil {
		return nil, false, s.recordDeletionFailure(inst, domain.DeletionStepDeleteBackups, ErrBackupPurgeNotConfigured)
	}
	// Work from the claimed row, not the pre-claim snapshot.
	if inst, err = s.store.FindByProjectID(projectID); err != nil || inst == nil {
		return nil, false, fmt.Errorf("%w: %s", ErrProjectNotFound, projectID)
	}
	return inst, deleteBackups, nil
}

// DeletionObserver is told when a project is claimed for teardown. It exists
// for in-process caches that would otherwise keep treating the project as
// live until their own entry expires.
type DeletionObserver interface {
	ProjectDeleting(projectID string)
}

// CredentialObserver is told each time a project's role password is replaced,
// so a cache opened with the old one drops it.
type CredentialObserver interface {
	CredentialsRotated(projectID string)
}

// AddCredentialObserver registers an observer of rotated passwords.
func (s *ProvisioningService) AddCredentialObserver(o CredentialObserver) {
	s.credentialObservers = append(s.credentialObservers, o)
}

// AddDeletionObserver registers an observer of teardown claims.
func (s *ProvisioningService) AddDeletionObserver(o DeletionObserver) {
	s.deletionObservers = append(s.deletionObservers, o)
}

// SetOperationClaimer replaces the default in-process lifecycle lease. Wire
// the advisory-lock claimer when several control-plane replicas share a
// database; the same claimer must be given to the pause service, or the two
// will not exclude one another.
func (s *ProvisioningService) SetOperationClaimer(c ProjectOperationClaimer) { s.deletionClaimer = c }

func (s *ProvisioningService) claimer() ProjectOperationClaimer {
	s.claimerOnce.Do(func() {
		if s.deletionClaimer == nil {
			s.deletionClaimer = newInProcessOperationClaimer()
		}
	})
	return s.deletionClaimer
}

// RetainedBackupPrefix is the object-store prefix a deleted project's backups
// are kept under when the deletion did not ask for them to be purged. The
// delete response carries it because once the row is gone nothing else names
// it: the platform has no endpoint that lists or purges backups of a project
// it no longer has a record of.
func (s *ProvisioningService) RetainedBackupPrefix(inst *domain.DatabaseInstance) (string, bool) {
	keyPrefix, ok := s.backupKeyPrefix()
	if !ok && inst.DeploymentMode == domain.ModeDocker {
		// Docker's layout is whatever key prefix the purger was wired with.
		// Without one, any prefix we returned would name the wrong place.
		return "", false
	}
	prefixes, err := projectBackupPrefixes(inst.DeploymentMode, engineOf(inst), inst.OrgID, inst.ProjectID, keyPrefix)
	if err != nil || len(prefixes) == 0 {
		return "", false
	}
	return prefixes[0], true
}

// backupKeyPrefix is the docker-mode key prefix the purger was wired with,
// and whether there is a purger to have been wired at all.
func (s *ProvisioningService) backupKeyPrefix() (string, bool) {
	if s.backupPurger == nil {
		return "", false
	}
	return s.backupPurger.DockerKeyPrefix(), true
}

// deletionSteps is the teardown order. NATS goes first so nothing
// reconnects to a database that is about to disappear; the provisioner then
// removes the database resources and waits them out; backups are purged only
// once those resources are gone; the credentials that reach them are removed
// last, and the row itself only after all of it.
func (s *ProvisioningService) deletionSteps(deleteBackups bool) []deletionStep {
	steps := []deletionStep{}
	// The public port stops answering before anything else is touched: a
	// teardown that then stalls must not leave an address the outside
	// world can still dial into a half-removed project. The port goes into
	// quarantine here, not back into the pool.
	if s.endpoints != nil {
		steps = append(steps, deletionStep{domain.DeletionStepReleaseEndpoint, s.releasePublicEndpoint})
	}
	// S3 keys reach the project's files from outside; they stop working next.
	if s.s3KeyPurger != nil {
		steps = append(steps, deletionStep{domain.DeletionStepRevokeS3Keys, s.purgeProjectS3Keys})
	}
	// Sites are public too, so they stop being served next.
	if s.sitePurger != nil {
		steps = append(steps, deletionStep{domain.DeletionStepDeleteSites, s.purgeProjectSites})
	}
	if s.backupSchedules != nil {
		steps = append(steps, deletionStep{domain.DeletionStepStopBackupSchedule, s.stopBackupSchedule})
	}
	steps = append(steps, deletionStep{domain.DeletionStepRevokeNats, s.revokeNatsCredentials})
	// A replica's access on its source goes before the replica's cluster does, so the source never admits a login for nothing.
	if _, ok := s.replicaBuilder.(replicaAccessRemover); ok {
		steps = append(steps, deletionStep{domain.DeletionStepRemoveReplicaAccess, s.removeReplicaAccess})
	}
	// On a single host the apps share the database's network, so they go while it stands.
	if s.workloadTeardown != nil {
		steps = append(steps, deletionStep{domain.DeletionStepDeleteAppWorkloads, s.teardownAppWorkloads})
	}
	steps = append(steps, deletionStep{domain.DeletionStepDeleteResources, s.deleteDatabaseResources})
	// Nothing writes new lines once the resources are gone; queued before the
	// backup purge, whose failure ends this teardown short of the record.
	if s.logDeletion.queue != nil {
		steps = append(steps, deletionStep{domain.DeletionStepQueueLogDeletion, s.queueLogDeletion})
	}
	if deleteBackups {
		steps = append(steps, deletionStep{domain.DeletionStepDeleteBackups, s.purgeBackups})
	}
	// The project's stored files go whatever the caller decided about
	// backups: keeping backups is a choice about backups. With no object
	// store wired there is nothing to clear, so the step is absent rather
	// than present and failing.
	if s.objectPurger != nil {
		steps = append(steps, deletionStep{domain.DeletionStepDeleteObjects, s.purgeProjectObjects})
	}
	// The app rows go once the namespace their workloads ran in is gone.
	if s.appPurger != nil {
		steps = append(steps, deletionStep{domain.DeletionStepDeleteApps, s.purgeProjectApps})
	}
	// Kept backups outlive the row, so they are dated for purging before it goes.
	if !deleteBackups && s.retainedBackups != nil {
		steps = append(steps, deletionStep{domain.DeletionStepRetainBackups, s.recordRetainedBackups})
	}
	return append(steps,
		deletionStep{domain.DeletionStepDeleteVault, s.deleteVaultCredentials},
		deletionStep{domain.DeletionStepDeleteRecord, s.deleteProjectRecord},
	)
}

// recordDeletionFailure persists which step failed and why, then returns the
// original error so the caller reports failure. The row stays in DELETING and
// the same DELETE resumes from it.
func (s *ProvisioningService) recordDeletionFailure(inst *domain.DatabaseInstance, step string, cause error) error {
	log.Printf("deletion of %s stopped at %s: %v", inst.ProjectID, step, cause)
	status := domain.StatusDeleting
	if step == domain.DeletionStepDeleteBackups {
		// The project's resources are gone by now; only the backup objects
		// are outstanding, which is what POST /backups/purge retries.
		status = domain.StatusBackupsPendingDelete
	}
	if err := s.store.RecordDeletionFailure(inst.ProjectID, status, step, cause.Error()); err != nil {
		log.Printf(warnPersistFmt, err)
	}
	return fmt.Errorf("deletion step %s: %w", step, cause)
}

// releasePublicEndpoint removes the project's public database Service, frees
// its port into quarantine and drops the endpoint record. Idempotent, so a
// teardown retried from the top runs it again harmlessly.
func (s *ProvisioningService) releasePublicEndpoint(ctx context.Context, inst *domain.DatabaseInstance) error {
	return s.endpoints.Release(ctx, inst)
}

// revokeNatsCredentials drops the project's bus identity so a surviving
// watcher pod cannot reconnect and keep publishing after the project is gone.
func (s *ProvisioningService) revokeNatsCredentials(ctx context.Context, inst *domain.DatabaseInstance) error {
	return s.natsCreds.RevokeProject(ctx, inst.ProjectID)
}

// deleteDatabaseResources hands teardown to the provisioner, which returns
// only once its resources are observed gone.
func (s *ProvisioningService) deleteDatabaseResources(ctx context.Context, inst *domain.DatabaseInstance) error {
	if inst.NoDatabase {
		return s.deleteProjectNamespace(ctx, inst)
	}
	prov, ok := s.factory.Get(inst.DBType)
	if !ok {
		return fmt.Errorf("no provisioner for database type %s", inst.DBType)
	}
	return prov.Deprovision(ctx, inst.Namespace, inst.ProjectID)
}

// deleteProjectNamespace tears down a project created without a database:
// its namespace and whatever apps ran there. A database that was being added
// when the teardown claimed the project lives in the same namespace and goes
// with it. The Postgres provisioner owns namespace teardown and its wait;
// every step of it is idempotent against a namespace with no cluster.
func (s *ProvisioningService) deleteProjectNamespace(ctx context.Context, inst *domain.DatabaseInstance) error {
	if inst.DeploymentMode != domain.ModeK8s {
		return nil
	}
	pg, err := s.postgresProvisioner()
	if err != nil {
		return err
	}
	return pg.Deprovision(ctx, inst.Namespace, inst.ProjectID)
}

// purgeBackups deletes the project's backup objects. A failure converts the
// row into the BACKUPS_PENDING_DELETE retry marker PurgeBackups works from,
// and is still reported to the caller.
func (s *ProvisioningService) purgeBackups(ctx context.Context, inst *domain.DatabaseInstance) error {
	deleted, err := s.backupPurger.Purge(ctx, inst)
	if errors.Is(err, ErrNoBackupsForMode) {
		log.Printf("backup purge skipped for %s: %v", inst.ProjectID, err)
		return nil
	}
	if err != nil {
		return err
	}
	log.Printf("backup purge for %s deleted %d objects", inst.ProjectID, deleted)
	return nil
}

// purgeProjectObjects clears everything the project stored, before the
// credentials and the record go. Afterwards nothing names those bytes: the
// catalogue rows are deleted with the record, and no endpoint lists a project
// the platform has no record of. Idempotent — a prefix that is already clear
// purges nothing and succeeds, so a retried teardown resumes here.
func (s *ProvisioningService) purgeProjectObjects(ctx context.Context, inst *domain.DatabaseInstance) error {
	deleted, err := s.objectPurger.PurgeProjectObjects(ctx, inst.ProjectID)
	if err != nil {
		return err
	}
	log.Printf("object purge for %s deleted %d objects", inst.ProjectID, deleted)
	return nil
}

// deleteProjectRecord removes the row. It runs last: until it does, the
// project remains visible as DELETING with everything needed to retry.
func (s *ProvisioningService) deleteProjectRecord(_ context.Context, inst *domain.DatabaseInstance) error {
	return s.store.Delete(inst.ProjectID)
}

// PurgeBackups retries the backup deletion for a row left in
// BACKUPS_PENDING_DELETE and removes the row once the prefix is clean. Live
// projects are refused so this can never be used to wipe a running
// project's backups. Returns the number of objects deleted.
func (s *ProvisioningService) PurgeBackups(ctx context.Context, projectID string) (int, error) {
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return 0, fmt.Errorf("%w: %s", ErrProjectNotFound, projectID)
	}
	if inst.Status != string(domain.StatusBackupsPendingDelete) {
		return 0, ErrBackupsNotPendingDelete
	}
	if s.backupPurger == nil {
		return 0, ErrBackupPurgeNotConfigured
	}
	return s.purgePendingBackups(ctx, inst)
}

// purgePendingBackups deletes the backups of a row in BACKUPS_PENDING_DELETE
// and removes the row once the prefix is clean. A failure is recorded on the
// row, which stays the retry marker. Idempotent: a prefix already clear
// purges nothing and succeeds.
func (s *ProvisioningService) purgePendingBackups(ctx context.Context, inst *domain.DatabaseInstance) (int, error) {
	deleted, err := s.backupPurger.Purge(ctx, inst)
	if err != nil {
		if rerr := s.store.RecordDeletionFailure(inst.ProjectID, domain.StatusBackupsPendingDelete,
			domain.DeletionStepDeleteBackups, "backup purge failed: "+err.Error()); rerr != nil {
			log.Printf(warnPersistFmt, rerr)
		}
		return deleted, err
	}
	log.Printf("backup purge retry for %s deleted %d objects", inst.ProjectID, deleted)
	return deleted, s.store.Delete(inst.ProjectID)
}

// retryBackupPurge is the sweep's retry of a pending purge. A mode with no
// platform backups has nothing to purge, so its marker is simply removed, as
// the teardown itself would have skipped it.
func (s *ProvisioningService) retryBackupPurge(ctx context.Context, inst *domain.DatabaseInstance) error {
	_, err := s.purgePendingBackups(ctx, inst)
	if errors.Is(err, ErrNoBackupsForMode) {
		log.Printf("backup purge skipped for %s: %v", inst.ProjectID, err)
		return s.store.Delete(inst.ProjectID)
	}
	return err
}

// deleteVaultCredentials removes every secret filed under the project and
// confirms the prefix is empty afterwards. These are live passwords on a
// real database, so a vault that is sealed or unreachable is a failure: the
// alternative is dropping the record that says the credentials exist.
func (s *ProvisioningService) deleteVaultCredentials(ctx context.Context, inst *domain.DatabaseInstance) error {
	if s.vault == nil {
		return nil
	}
	if s.vault.Sealed() {
		return errors.New("vault is sealed; project credentials cannot be removed")
	}
	// Path is project-scoped only — no orgSlug guessing.
	prefix := vaultProjectPrefix(inst.ProjectID)
	// A set or delete of the project's function secrets in flight finishes
	// before they are removed, not after.
	unlock, err := edgefn.LockProjectSecrets(ctx, inst.ProjectID)
	if err != nil {
		return fmt.Errorf("vault delete prefix %s: %w", prefix, err)
	}
	defer unlock()
	_, err = s.vault.DeletePrefix(prefix)
	if err != nil {
		return fmt.Errorf("vault delete prefix %s: %w", prefix, err)
	}
	left, err := s.vault.List(prefix)
	if err != nil {
		return fmt.Errorf("vault list prefix %s: %w", prefix, err)
	}
	if len(left) > 0 {
		return fmt.Errorf("vault still holds %d secret(s) under %s", len(left), prefix)
	}
	return nil
}

// vaultProjectPrefix is the canonical prefix for everything stored under a
// project. All credential / secret paths sit under this prefix.
func vaultProjectPrefix(projectID string) string {
	return fmt.Sprintf("projects/%s/", projectID)
}

// vaultCredentialPath builds the canonical credential path. role is e.g.
// "admin", "excalibase_app", "auth_admin", "cdc_watcher", "jwt_keys/anon_token".
func vaultCredentialPath(projectID, role string) string {
	return vaultCredentialPrefix(projectID) + role
}

// vaultCredentialPrefix is the path every one of a project's role credentials
// is filed under.
func vaultCredentialPrefix(projectID string) string {
	return fmt.Sprintf("projects/%s/credentials/", projectID)
}

func (s *ProvisioningService) GetInstance(projectID string) (*domain.DatabaseInstance, error) {
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil {
		return nil, err
	}
	if inst == nil {
		return nil, fmt.Errorf("project not found: %s", projectID)
	}
	return inst, nil
}

func (s *ProvisioningService) GetAllInstances() ([]*domain.DatabaseInstance, error) {
	return s.store.FindAll()
}

func (s *ProvisioningService) GetInstancesByOwner(ownerID string) ([]*domain.DatabaseInstance, error) {
	return s.store.FindByOwner(ownerID)
}

// notServableErr picks the sentinel that matches why the project may not be
// served, so a caller can tell a teardown from an unconfirmed restore.
func notServableErr(status string) error {
	switch status {
	case string(domain.StatusRestoring):
		return ErrProjectRestoring
	case string(domain.StatusPendingDeletion):
		return ErrScheduledForDeletion
	}
	return ErrProjectDeleting
}

// GetCredentials is the connection details of a project's database. With
// OneTimeCredentials on it carries no password at all and its connection
// string a <password> template: a password is shown once, at creation and at a
// reset, and never read back (EXC-759).
func (s *ProvisioningService) GetCredentials(ctx context.Context, projectID string) (*domain.CredentialsResponse, error) {
	creds, err := s.storedCredentials(ctx, projectID, s.oneTimeCredentials(ctx))
	if err != nil {
		return nil, err
	}
	if s.oneTimeCredentials(ctx) {
		return withoutPasswords(creds), nil
	}
	return withoutClusterAddress(creds), nil
}

// OneTimeCredentials reports whether database passwords are shown once and
// never read back (EXC-759).
func (s *ProvisioningService) OneTimeCredentials(ctx context.Context) bool {
	return s.oneTimeCredentials(ctx)
}

func (s *ProvisioningService) oneTimeCredentials(ctx context.Context) bool {
	return features.Enabled(ctx, s.flags, features.OneTimeCredentials)
}

// passwordSentinel stands where a connection string's password goes while the
// string is built as a template.
const (
	passwordSentinel = "PASSWORDPLACEHOLDER"
	hostSentinel     = "HOSTPLACEHOLDER"
	portSentinel     = "PORTPLACEHOLDER"
)

var hostPortPlaceholders = strings.NewReplacer(hostSentinel, "<host>", portSentinel, "<port>")

// storedCredentials reads the owner and reader passwords from the vault. It is
// for the platform's own use; no route returns its result unredacted while
// OneTimeCredentials is on. With template, the connection strings carry
// <password> where the password goes.
func (s *ProvisioningService) storedCredentials(ctx context.Context, projectID string, template bool) (*domain.CredentialsResponse, error) {
	inst, err := s.GetInstance(projectID)
	if err != nil {
		return nil, err
	}
	// Credentials of a project being torn down open a database that is
	// disappearing, and the roles behind them are about to be revoked. A
	// project still being restored has credentials nothing has proved work
	// — handing them out publishes a connection string for a database that
	// may never have recovered.
	if domain.IsNotServable(inst.Status) {
		return nil, fmt.Errorf("%w: %s", notServableErr(inst.Status), projectID)
	}
	if inst.NoDatabase {
		return nil, fmt.Errorf("%w: %s", domain.ErrNoDatabase, projectID)
	}

	password, err := s.OwnerPassword(projectID)
	if err != nil {
		return nil, err
	}
	readerPassword, err := s.readerPassword(ctx, projectID)
	if err != nil {
		return nil, err
	}
	// The cluster's own address is never put in a string a customer gets.
	inURL, urlHost, urlPort := password, hostSentinel, portSentinel
	if template {
		inURL = passwordSentinel
	}
	if inst.DBType == domain.MySQL {
		creds := mysqlCredentials(inst, password)
		creds.ConnectionURL = domain.MySQLURL(urlHost, urlPort, inst.Username, inURL, inst.DatabaseName)
		creds.JDBCURL = domain.MySQLJDBCURL(urlHost, urlPort, inst.DatabaseName)
		return withReader(creds, readerPassword), nil
	}
	port := 5432
	if inst.Port != nil {
		port = *inst.Port
	}

	connURL := url.URL{
		Scheme:   "postgresql",
		User:     url.UserPassword(inst.Username, inURL),
		Host:     net.JoinHostPort(urlHost, urlPort),
		Path:     "/" + inst.DatabaseName,
		RawQuery: url.Values{"sslmode": {inst.SSLMode}}.Encode(),
	}

	return withReader(&domain.CredentialsResponse{
		ProjectID:     projectID,
		Host:          inst.Host,
		ReadOnlyHost:  inst.ReadOnlyHost,
		Port:          port,
		DatabaseName:  inst.DatabaseName,
		Username:      inst.Username,
		Password:      password,
		SSLMode:       inst.SSLMode,
		ConnectionURL: connURL.String(),
	}, readerPassword), nil
}

// withoutClusterAddress is creds as a customer sees them: no internal host
// (the project's public endpoint is its own answer) and the connection
// strings' placeholders written as <host> and <port>.
func withoutClusterAddress(creds *domain.CredentialsResponse) *domain.CredentialsResponse {
	redacted := *creds
	redacted.ConnectionURL = hostPortPlaceholders.Replace(creds.ConnectionURL)
	redacted.JDBCURL = hostPortPlaceholders.Replace(creds.JDBCURL)
	redacted.Host, redacted.ReadOnlyHost = "", ""
	return &redacted
}

// withoutPasswords is withoutClusterAddress with every password removed and
// the connection strings' password written as <password>.
func withoutPasswords(creds *domain.CredentialsResponse) *domain.CredentialsResponse {
	redacted := withoutClusterAddress(creds)
	redacted.ConnectionURL = strings.ReplaceAll(redacted.ConnectionURL, passwordSentinel, "<password>")
	redacted.Password, redacted.ReaderPassword = "", ""
	return redacted
}

// readerPassword is the filed SELECT-only login's password, or "" while its
// feature is off or the project has none (EXC-675).
func (s *ProvisioningService) readerPassword(ctx context.Context, projectID string) (string, error) {
	if !features.Enabled(ctx, s.flags, features.DBReadRole) {
		return "", nil
	}
	filed, err := s.HasReaderLogin(projectID)
	if err != nil || !filed {
		return "", err
	}
	record, err := s.vault.Get(vaultCredentialPath(projectID, roleReader))
	if err != nil {
		return "", fmt.Errorf("read the read-only login: %w", err)
	}
	return record["password"], nil
}

// HasReaderLogin reports whether the project has a SELECT-only login on file.
func (s *ProvisioningService) HasReaderLogin(projectID string) (bool, error) {
	if s.vault == nil {
		return false, nil
	}
	filed, err := s.filedCredentialPaths(projectID)
	if err != nil {
		return false, err
	}
	return filed[vaultCredentialPath(projectID, roleReader)], nil
}

func withReader(creds *domain.CredentialsResponse, readerPassword string) *domain.CredentialsResponse {
	if readerPassword != "" {
		creds.ReaderUsername, creds.ReaderPassword = roleReader, readerPassword
	}
	return creds
}

func (s *ProvisioningService) SetDeletionProtection(projectID string, enabled bool) error {
	inst, err := s.GetInstance(projectID)
	if err != nil {
		return err
	}
	if inst.Status == string(domain.StatusPendingDeletion) {
		return fmt.Errorf("%w: %s", ErrScheduledForDeletion, projectID)
	}
	inst.DeletionProtection = &enabled
	// Pinned to the status read, so a DELETE that scheduled the project in
	// between is not written back over.
	return s.store.UpdateIfStatus(inst, inst.Status)
}

// execRoleSQL executes a psql command in the appropriate container (Docker or K8s).
func (s *ProvisioningService) execRoleSQL(ctx context.Context, namespace, primaryPod string, cmd []string) error {
	if s.dockerClient != nil {
		exitCode, err := s.dockerClient.ExecInContainer(ctx, namespace, cmd)
		if err != nil {
			return fmt.Errorf("exec role creation (docker): %w", err)
		}
		if exitCode != 0 {
			return fmt.Errorf("exec role creation (docker): psql exit code %d", exitCode)
		}
		return nil
	}
	if s.k8sClient != nil {
		output, err := s.k8sClient.ExecInPod(ctx, namespace, primaryPod, "postgres", cmd)
		if err != nil {
			return fmt.Errorf("exec role creation (k8s): %w (output: %s)", err, output)
		}
	}
	return nil
}

func boolPtr(b bool) *bool { return &b }
func intPtr(i int) *int    { return &i }

// errNotEnoughCapacity is the short refusal a caller gets when the cluster
// lacks room; the numbers go to the server log only.
var errNotEnoughCapacity = errors.New("not enough capacity right now — try again later or contact support")

// checkClusterCapacity refuses the provision if the cluster lacks headroom
// for `tier.Instances` postgres pods of (tier.CPU, tier.Memory) plus the
// per-project sidecars (watcher + deno-runtime).
//
// Best-effort: if capacity lookup itself errors (operator unavailable, etc.)
// we log and let the provision proceed — better to fail at WAITING_FOR_READY
// than block on a flaky API call. This is the only place we trade hard
// enforcement for a soft warning; everywhere else upstream errors are fatal.
// A DocumentDB project set up for realtime runs a document watcher beside
// them (documentWatcher).
func (s *ProvisioningService) checkClusterCapacity(tier config.TierConfig, documentWatcher bool) error {
	cap, err := s.k8sClient.GetClusterCapacity(context.Background())
	if err != nil {
		log.Printf("WARN: cluster capacity lookup failed (proceeding anyway): %v", err)
		return nil
	}
	// Stamp the configured headroom % so FreeCPUMilli / FreeMemBytes
	// account for our extra safety buffer on top of kubelet's Allocatable.
	cap.HeadroomPercent = s.capacityHeadroomPercent
	pods := int64(max(tier.Instances, 1) + projectSidecarPods)
	if documentWatcher {
		pods++
	}
	if err := requirePodSlots(cap, pods, "provision tier "+tier.CPUString()); err != nil {
		return err
	}
	// Allocatable=0 means we couldn't read node status (mock or stale API
	// cache). Treat as "capacity unknown" rather than blocking every
	// provision — the WAITING_FOR_READY timeout still catches real OOMs.
	if cap.AllocatableCPUMilli == 0 || cap.AllocatableMemBytes == 0 {
		return nil
	}

	cpu, mem, err := TierResourceFootprint(tier)
	if err != nil {
		log.Printf("WARN: tier resource parse failed (proceeding anyway): %v", err)
		return nil
	}
	if documentWatcher {
		cpu += documentWatcherCPUMilli
		mem += documentWatcherMemBytes
	}

	if cap.FreeCPUMilli() < cpu {
		// Detailed numbers go to the server log so operators can size up.
		// End user sees only a short, actionable message — no milli-CPU,
		// no allocatable counts, no signal about cluster sizing.
		log.Printf("INFO: provision refused (CPU): tier=%s need=%dm free=%dm allocatable=%dm requested=%dm headroom=%d%%",
			tier.CPUString(), cpu, cap.FreeCPUMilli(), cap.AllocatableCPUMilli, cap.RequestedCPUMilli, cap.HeadroomPercent)
		return errNotEnoughCapacity
	}
	if cap.FreeMemBytes() < mem {
		log.Printf("INFO: provision refused (memory): tier=%s need=%d free=%d allocatable=%d requested=%d headroom=%d%%",
			tier.MemoryString(), mem, cap.FreeMemBytes(), cap.AllocatableMemBytes, cap.RequestedMemBytes, cap.HeadroomPercent)
		return errNotEnoughCapacity
	}
	return nil
}

// TierResourceFootprint converts a tier's CPU/memory strings + instance count
// into total milli-CPU and bytes the project would request from the cluster.
// Sidecars (watcher 50m/128Mi + deno-runtime 10m/64Mi) are added once per
// project regardless of instance count. Exported so the /api/capacity
// handler can compute per-tier project headroom.
func TierResourceFootprint(tier config.TierConfig) (cpuMilli, memBytes int64, err error) {
	pgCPU, err := resource.ParseQuantity(tier.CPU)
	if err != nil {
		return 0, 0, fmt.Errorf("parse tier cpu %q: %w", tier.CPU, err)
	}
	pgMem, err := resource.ParseQuantity(tier.Memory)
	if err != nil {
		return 0, 0, fmt.Errorf("parse tier memory %q: %w", tier.Memory, err)
	}
	instances := int64(tier.Instances)
	if instances < 1 {
		instances = 1
	}
	cpuMilli = pgCPU.MilliValue()*instances + 60       // watcher 50m + deno 10m
	memBytes = pgMem.Value()*instances + 192*1024*1024 // watcher 128Mi + deno 64Mi
	return cpuMilli, memBytes, nil
}

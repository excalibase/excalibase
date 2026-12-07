package provisioner

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/natsauth"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

const primaryPodSuffix = "-postgres-1"

const clusterNameSuffix = "-postgres"

// watcherReleaseName is the Helm release of the per-project CDC watcher.
const watcherReleaseName = "excalibase-watcher"

// watcherImageRepository must stay equal to the chart's own default, which is
// what a chart installed outside this code gets (EXC-432).
const watcherImageRepository = "excalibase/excalibase-watcher-go"

// CNPG declarative hibernation (operator >= 1.20): the annotation drives
// a clean shutdown that deletes the pods but keeps the PVCs; the
// condition is what the operator reports back while hibernated.
const (
	hibernationAnnotation = "cnpg.io/hibernation"
	hibernationCondition  = hibernationAnnotation
	hibernationOn         = "on"
	hibernationOff        = "off"

	defaultResumeTimeout = 5 * time.Minute
	defaultResumePoll    = 5 * time.Second

	// Teardown budget. CNPG finalizers plus PVC release routinely take a
	// couple of minutes on a busy node, so the wait is generous; it is
	// bounded so a wedged namespace surfaces as a failure, not a hang.
	defaultDeletionTimeout = 5 * time.Minute
	defaultDeletionPoll    = 2 * time.Second
	// cnpgPodSelector matches the pods CNPG runs for a cluster. Scoping the
	// pause wait to them leaves unrelated workloads in the namespace — the
	// tenant's Deno runtime, for instance — out of the question.
	cnpgPodSelector = "cnpg.io/podRole=instance"
)

// PostgreSQLProvisioner provisions PostgreSQL via CloudNativePG operator.
type PostgreSQLProvisioner struct {
	client           k8s.KubeClient
	watcherChartPath string
	// watcherImage is the full reference every tenant's watcher runs, pinned
	// by the install (WATCHER_IMAGE). Empty refuses to deploy (EXC-346).
	watcherImage   string
	resumeTimeout  time.Duration
	resumePoll     time.Duration
	deletionPoller Poller
	// pausePoller bounds the wait for the hibernated cluster's pods to go
	// away. CNPG shuts postgres down cleanly, so this is a wait on a real
	// shutdown, not on an API call.
	pausePoller Poller
	// publicDomainSuffix is the suffix public endpoint names hang off; empty
	// when the platform offers no public endpoints.
	publicDomainSuffix string
	// queryStats turns on pg_stat_statements in the clusters it creates (EXC-654).
	queryStats bool
	// documentDBRealtime sets new DocumentDB clusters up for realtime and
	// documentWatcherImage is what their document watcher runs (EXC-929).
	documentDBRealtime   bool
	documentWatcherImage string
}

// SetQueryStats decides whether new clusters carry pg_stat_statements.
func (p *PostgreSQLProvisioner) SetQueryStats(on bool) { p.queryStats = on }

// SetPublicDomainSuffix names the suffix under which a project's public
// endpoint is dialled, so its server certificate can carry that name.
func (p *PostgreSQLProvisioner) SetPublicDomainSuffix(suffix string) { p.publicDomainSuffix = suffix }

func (p *PostgreSQLProvisioner) serverAltDNSNames(projectID string) ([]string, error) {
	return PublicServerNames(projectID, p.publicDomainSuffix)
}

// PublicServerNames is the public name a client verifying a project's
// server certificate dials, or nothing when the platform has no public
// endpoints.
func PublicServerNames(projectID, domainSuffix string) ([]string, error) {
	if domainSuffix == "" {
		return nil, nil
	}
	host, err := domain.DBEndpointHost(projectID, domainSuffix)
	if err != nil {
		return nil, fmt.Errorf("public endpoint name: %w", err)
	}
	return []string{host}, nil
}

// SetWatcherImage pins the image every tenant's watcher runs.
func (p *PostgreSQLProvisioner) SetWatcherImage(reference string) { p.watcherImage = reference }

// splitImageReference splits "repo:tag[@digest]" into the chart's repository
// and tag values; the chart renders them back as "repository:tag".
func splitImageReference(reference string) (repository, tag string, err error) {
	name, digest, hasDigest := strings.Cut(reference, "@")
	slash := strings.LastIndex(name, "/")
	colon := strings.LastIndex(name, ":")
	if colon <= slash {
		return "", "", fmt.Errorf("image %q has no tag", reference)
	}
	repository, tag = name[:colon], name[colon+1:]
	if hasDigest {
		tag += "@" + digest
	}
	return repository, tag, nil
}

func NewPostgreSQLProvisioner(client k8s.KubeClient, watcherChartPath string) *PostgreSQLProvisioner {
	return &PostgreSQLProvisioner{
		client:           client,
		watcherChartPath: watcherChartPath,
		resumeTimeout:    defaultResumeTimeout,
		resumePoll:       defaultResumePoll,
		deletionPoller:   NewPoller(defaultDeletionPoll, defaultDeletionTimeout),
		pausePoller:      NewPoller(defaultDeletionPoll, defaultDeletionTimeout),
	}
}

// SetDeletionPoller overrides how long teardown waits for the cluster and
// the namespace to actually disappear.
func (p *PostgreSQLProvisioner) SetDeletionPoller(poller Poller) {
	p.deletionPoller = poller
}

// SetPausePoller overrides how long a pause waits for the hibernated
// cluster's pods to stop running.
func (p *PostgreSQLProvisioner) SetPausePoller(poller Poller) {
	p.pausePoller = poller
}

// StopReplication removes the tenant watcher. Its logical-replication
// session keeps a connection open on the primary, and CNPG's smart shutdown
// waits for open connections to close before it stops postgres — so a
// hibernation requested with the watcher still streaming takes minutes to
// take effect (EXC-363). The watcher is reinstalled on resume, by the
// control plane, which holds its credentials.
func (p *PostgreSQLProvisioner) StopReplication(ctx context.Context, namespace, _ string) error {
	return p.stopWatchers(ctx, namespace)
}

// stopWatchers removes the row watcher and the document watcher (EXC-929).
// A release that is not installed is already what is asked for.
func (p *PostgreSQLProvisioner) stopWatchers(ctx context.Context, namespace string) error {
	for _, release := range []string{watcherReleaseName, documentWatcherReleaseName} {
		if err := p.client.UninstallHelmChart(ctx, namespace, release); err != nil {
			return fmt.Errorf("stop tenant watcher: %w", err)
		}
	}
	return nil
}

func (p *PostgreSQLProvisioner) SupportedType() domain.DatabaseType {
	return domain.PostgreSQL
}

func (p *PostgreSQLProvisioner) provisionNamespace(ctx context.Context, req domain.ProvisioningRequest, projectID, namespace string) error {
	if err := p.client.CreateProjectNamespace(ctx, namespace, req.OrgID); err != nil {
		return fmt.Errorf("create namespace: %w", err)
	}
	if err := p.createBackupStore(ctx, req, projectID, namespace, NewProvisionContext(nil, nil)); err != nil {
		return err
	}
	// Before the cluster: the gateway container's env reads this Secret, and
	// a pod whose env cannot be resolved does not start (EXC-409).
	return EnsureDocumentDBCredential(ctx, p.client, namespace, projectID, req.DocumentDB)
}

func (p *PostgreSQLProvisioner) provisionCRD(ctx context.Context, req domain.ProvisioningRequest, tier config.TierConfig, projectID, namespace string) error {
	image, err := config.PostgresImage(req.PostgresVersion)
	if err != nil {
		return fmt.Errorf("resolve postgres image: %w", err)
	}
	altNames, err := p.serverAltDNSNames(projectID)
	if err != nil {
		return err
	}
	opts := k8s.PostgreSQLClusterOpts{
		ProjectID:      projectID,
		Infra:          domain.NewInfraNames(projectID),
		Namespace:      namespace,
		Tier:           tier,
		StorageClass:   req.StorageClass,
		ImageName:      image,
		DatabaseName:   req.DatabaseName,
		MasterUsername: req.MasterUsername,
		Parameters:     req.Parameters,
		Tags:           req.Tags,
		// The extension's libraries must be preloaded by the cluster that is
		// about to be created; there is no later opportunity (EXC-409). The
		// gateway image travels with it so the cluster, not the plugin's
		// default, decides what runs in this tenant's pod.
		DocumentDB:             req.DocumentDB,
		DocumentDBGatewayImage: config.DocumentDBGatewayImage(),
		ServerAltDNSNames:      altNames,
		QueryStats:             p.queryStats,
		DocumentDBRealtime:     p.documentDBRealtime,
	}
	opts.Backup = clusterBackupOpts(req)
	cluster := k8s.BuildPostgreSQLCluster(opts)
	if err := p.client.ApplyCRD(ctx, k8s.CNPGClusterGVR, namespace, cluster); err != nil {
		return fmt.Errorf("deploy cluster CRD: %w", err)
	}
	return nil
}

func (p *PostgreSQLProvisioner) waitForAllPods(ctx context.Context, tier config.TierConfig, projectID, namespace string) error {
	primaryPod := domain.NewInfraNames(projectID).PostgresPrimaryPod()
	if err := p.waitForPodReady(ctx, namespace, primaryPod, 5*time.Minute); err != nil {
		return fmt.Errorf("waiting for ready: %w", err)
	}
	for i := 2; i <= tier.Instances; i++ {
		pod := domain.NewInfraNames(projectID).PostgresPod(i)
		if err := p.waitForPodReady(ctx, namespace, pod, 3*time.Minute); err != nil {
			return fmt.Errorf("waiting for replica %d: %w", i, err)
		}
	}
	return nil
}

func (p *PostgreSQLProvisioner) provisionScheduledBackup(ctx context.Context, req domain.ProvisioningRequest, projectID, namespace string) error {
	backup, err := k8s.BuildScheduledBackup(domain.NewInfraNames(projectID), namespace, req.Backup.Schedule)
	if err != nil {
		return err
	}
	if err := p.client.ApplyCRD(ctx, k8s.CNPGScheduledBackupGVR, namespace, backup); err != nil {
		return fmt.Errorf("configure backup: %w", err)
	}
	return nil
}

// validateBackup refuses, before anything exists, a backup CloudNativePG
// could not run or that has nowhere to go.
func validateBackup(req domain.ProvisioningRequest) error {
	if err := validateBackupSchedule(req); err != nil {
		return err
	}
	return validateBackupStore(req)
}

// validateBackupSchedule refuses, before anything exists, a backup whose
// schedule CloudNativePG would not run as written. There is no fallback.
func validateBackupSchedule(req domain.ProvisioningRequest) error {
	if req.Backup == nil || !req.Backup.Enabled {
		return nil
	}
	return k8s.ValidateBackupSchedule(req.Backup.Schedule)
}

// ErrBackupStoreMissing refuses a project with backups on and no object store
// to write them to.
var ErrBackupStoreMissing = errors.New("backups are enabled but no backup object store is configured")

// validateBackupStore refuses, before anything exists, backups that have
// nowhere to go. There is no default store.
func validateBackupStore(req domain.ProvisioningRequest) error {
	if req.Backup != nil && req.Backup.Enabled && req.Backup.S3 == nil {
		return ErrBackupStoreMissing
	}
	return nil
}

// clusterBackupOpts is the cluster's backups, or nil when the project has none.
func clusterBackupOpts(req domain.ProvisioningRequest) *k8s.BackupOpts {
	if req.Backup == nil || !req.Backup.Enabled || req.Backup.S3 == nil {
		return nil
	}
	return &k8s.BackupOpts{
		Schedule:      req.Backup.Schedule,
		RetentionDays: req.Backup.Retention,
		EndpointURL:   req.Backup.S3.Endpoint,
		Bucket:        req.Backup.S3.Bucket,
		SecretName:    k8s.BackupCredentialsSecretName,
	}
}

// createBackupStore writes the project's object-store credentials and the
// ObjectStore the Barman Cloud plugin archives through. Both live in the
// project namespace, whose deletion removes them.
func (p *PostgreSQLProvisioner) createBackupStore(ctx context.Context, req domain.ProvisioningRequest, projectID, namespace string, pc *ProvisionContext) error {
	backup := clusterBackupOpts(req)
	if backup == nil {
		return nil
	}
	pc.SetStep("create backup secret")
	data, err := k8s.BackupCredentialsSecretData(req.Backup.S3)
	if err != nil {
		return err
	}
	if err := p.client.CreateSecret(ctx, namespace, k8s.BackupCredentialsSecretName, data); err != nil {
		return fmt.Errorf("create backup secret: %w", err)
	}
	pc.SetStep("create backup object store")
	store, err := k8s.BuildBackupObjectStore(projectID, namespace, backup.Store(), backup.RetentionDays)
	if err != nil {
		return err
	}
	if err := p.client.ApplyCRD(ctx, k8s.ObjectStoreGVR, namespace, store); err != nil {
		return fmt.Errorf("create backup object store (is the Barman Cloud plugin installed?): %w", err)
	}
	return nil
}

func (p *PostgreSQLProvisioner) Provision(ctx context.Context, req domain.ProvisioningRequest, tier config.TierConfig, cb StageCallback) (*ProvisioningResult, error) {
	projectID := req.ProjectName
	namespace := fmt.Sprintf("%s-%s", req.OrgID, req.ProjectName)

	cb(domain.StageValidating)
	if err := validateBackup(req); err != nil {
		return nil, err
	}

	// Stage 2: Namespace + optional backup secret
	cb(domain.StageNamespaceCreation)
	if err := p.provisionNamespace(ctx, req, projectID, namespace); err != nil {
		return nil, err
	}

	// Stage 3: CRD
	cb(domain.StageCRDDeployment)
	if err := p.provisionCRD(ctx, req, tier, projectID, namespace); err != nil {
		return nil, err
	}

	// Stage 4: Wait for pods
	cb(domain.StageWaitingForReady)
	if err := p.waitForAllPods(ctx, tier, projectID, namespace); err != nil {
		return nil, err
	}
	if err := EnsureDocumentDBService(ctx, p.client, namespace, projectID, req.DocumentDB); err != nil {
		return nil, err
	}

	// Stage 5: Credentials
	cb(domain.StageCredentialGeneration)
	creds, err := p.extractCredentials(ctx, namespace, domain.NewInfraNames(projectID).PostgresOwnerSecret(), projectID)
	if err != nil {
		return nil, fmt.Errorf("extract credentials: %w", err)
	}

	// Stage 6: Backup
	if req.Backup != nil && req.Backup.Enabled {
		cb(domain.StageBackupConfiguration)
		if err := p.provisionScheduledBackup(ctx, req, projectID, namespace); err != nil {
			return nil, err
		}
	}

	cb(domain.StageMetricsSetup)
	// Stage 8: Watcher deployment deferred to service layer (after cdc_watcher role).
	cb(domain.StageWatcherDeployment)
	cb(domain.StageCompleted)

	creds.Namespace = namespace
	return creds, nil
}

// ProvisionWithRollback mirrors Provision but uses ProvisionContext for stage/step
// tracking and registers compensation actions so the service layer can roll back
// on failure. Namespace delete is the single atomic cleanup that covers stages 2-8
// (CNPG cluster CRD, pods, PVCs, backup secret, scheduled backup, helm watcher are
// all inside the namespace).
func (p *PostgreSQLProvisioner) ProvisionWithRollback(ctx context.Context, req domain.ProvisioningRequest, tier config.TierConfig, pc *ProvisionContext) (*ProvisioningResult, error) {
	projectID := req.ProjectName
	namespace := fmt.Sprintf("%s-%s", req.OrgID, req.ProjectName)

	// Stage 1: Validate
	pc.SetStage(domain.StageValidating)
	if err := validateBackup(req); err != nil {
		return nil, pc.Fail(err)
	}

	// Stage 2: Namespace + backup secret
	if err := p.stageNamespace(ctx, req, projectID, namespace, pc); err != nil {
		return nil, err
	}

	// Stage 3: CRD (inside namespace — covered by namespace cleanup)
	if err := p.stageCRD(ctx, req, tier, projectID, namespace, pc); err != nil {
		return nil, err
	}

	// Stage 4: Wait for pods
	if err := p.stageWaitForPods(ctx, tier, projectID, namespace, pc); err != nil {
		return nil, err
	}
	pc.SetStep("create documentdb gateway service")
	if err := EnsureDocumentDBService(ctx, p.client, namespace, projectID, req.DocumentDB); err != nil {
		return nil, pc.Fail(err)
	}

	// Stage 5: Credentials
	pc.SetStage(domain.StageCredentialGeneration)
	pc.SetStep("read postgres-app secret")
	secretName := domain.NewInfraNames(projectID).PostgresOwnerSecret()
	creds, err := p.extractCredentials(ctx, namespace, secretName, projectID)
	if err != nil {
		return nil, pc.Fail(fmt.Errorf("extract credentials: %w", err))
	}

	// Stage 6: Backup
	if req.Backup != nil && req.Backup.Enabled {
		if err := p.stageBackup(ctx, req, projectID, namespace, pc); err != nil {
			return nil, err
		}
	}

	// Stage 7: Metrics (no-op)
	pc.SetStage(domain.StageMetricsSetup)

	// Stage 8: Watcher deployment is deferred to the service layer (see
	// PostgreSQLProvisioner.DeployWatcher). The cdc_watcher role does not
	// exist until createProjectRoles runs in finalizeProvisioning, so
	// deploying here races the role SQL and crashloops the watcher.
	pc.SetStage(domain.StageWatcherDeployment)

	// Stage 9: Done
	pc.SetStage(domain.StageCompleted)
	creds.Namespace = namespace
	return creds, nil
}

func (p *PostgreSQLProvisioner) stageNamespace(ctx context.Context, req domain.ProvisioningRequest, projectID, namespace string, pc *ProvisionContext) error {
	pc.SetStage(domain.StageNamespaceCreation)
	if err := p.ensureNamespace(ctx, req, namespace, pc); err != nil {
		return err
	}
	if err := p.createBackupStore(ctx, req, projectID, namespace, pc); err != nil {
		return pc.Fail(err)
	}
	// Before the cluster: the gateway container's env reads this Secret, and
	// a pod whose env cannot be resolved does not start (EXC-409).
	pc.SetStep("create documentdb credential")
	if err := EnsureDocumentDBCredential(ctx, p.client, namespace, projectID, req.DocumentDB); err != nil {
		return pc.Fail(err)
	}
	return nil
}

// ensureNamespace creates the project's namespace, or, for a database added
// to a project that already has one, checks it is there. A missing namespace
// is a failure, never a reason to create one the project's quota and fence
// were not set up with.
func (p *PostgreSQLProvisioner) ensureNamespace(ctx context.Context, req domain.ProvisioningRequest, namespace string, pc *ProvisionContext) error {
	if req.IntoExistingNamespace {
		pc.SetStep("find namespace")
		exists, err := p.client.NamespaceExists(ctx, namespace)
		if err != nil {
			return pc.Fail(fmt.Errorf("find namespace: %w", err))
		}
		if !exists {
			return pc.Fail(fmt.Errorf("the project's namespace %s does not exist", namespace))
		}
		// The namespace holds the project's apps, so a rollback never deletes
		// it: it removes the database's own resources, whichever were made.
		pc.RegisterCleanup("remove database from namespace "+namespace, func(ctx context.Context) error {
			return p.RemoveDatabase(ctx, namespace, req.ProjectName)
		})
		return nil
	}
	pc.SetStep("create namespace")
	if err := p.client.CreateProjectNamespace(ctx, namespace, req.OrgID); err != nil {
		return pc.Fail(fmt.Errorf("create namespace: %w", err))
	}
	pc.RegisterCleanup("delete namespace "+namespace, func(ctx context.Context) error {
		return p.client.DeleteNamespace(ctx, namespace)
	})
	return nil
}

func (p *PostgreSQLProvisioner) stageCRD(ctx context.Context, req domain.ProvisioningRequest, tier config.TierConfig, projectID, namespace string, pc *ProvisionContext) error {
	pc.SetStage(domain.StageCRDDeployment)
	pc.SetStep("apply CNPG cluster")
	image, err := config.PostgresImage(req.PostgresVersion)
	if err != nil {
		return pc.Fail(fmt.Errorf("resolve postgres image: %w", err))
	}
	altNames, err := p.serverAltDNSNames(projectID)
	if err != nil {
		return pc.Fail(err)
	}
	opts := k8s.PostgreSQLClusterOpts{
		ProjectID:      projectID,
		Infra:          domain.NewInfraNames(projectID),
		Namespace:      namespace,
		Tier:           tier,
		StorageClass:   req.StorageClass,
		ImageName:      image,
		DatabaseName:   req.DatabaseName,
		MasterUsername: req.MasterUsername,
		Parameters:     req.Parameters,
		Tags:           req.Tags,
		// The extension's libraries must be preloaded by the cluster that is
		// about to be created; there is no later opportunity (EXC-409). The
		// gateway image travels with it so the cluster, not the plugin's
		// default, decides what runs in this tenant's pod.
		DocumentDB:             req.DocumentDB,
		DocumentDBGatewayImage: config.DocumentDBGatewayImage(),
		ServerAltDNSNames:      altNames,
		QueryStats:             p.queryStats,
		DocumentDBRealtime:     p.documentDBRealtime,
	}
	opts.Backup = clusterBackupOpts(req)
	cluster := k8s.BuildPostgreSQLCluster(opts)
	if err := p.client.ApplyCRD(ctx, k8s.CNPGClusterGVR, namespace, cluster); err != nil {
		return pc.Fail(fmt.Errorf("deploy cluster CRD: %w", err))
	}
	return nil
}

func (p *PostgreSQLProvisioner) stageWaitForPods(ctx context.Context, tier config.TierConfig, projectID, namespace string, pc *ProvisionContext) error {
	pc.SetStage(domain.StageWaitingForReady)
	pc.SetStep("primary pod")
	primaryPod := domain.NewInfraNames(projectID).PostgresPrimaryPod()
	if err := p.waitForPodReady(ctx, namespace, primaryPod, 5*time.Minute); err != nil {
		return pc.Fail(fmt.Errorf("primary pod: %w", err))
	}
	for i := 2; i <= tier.Instances; i++ {
		pc.SetStep(fmt.Sprintf("replica %d", i))
		pod := domain.NewInfraNames(projectID).PostgresPod(i)
		if err := p.waitForPodReady(ctx, namespace, pod, 3*time.Minute); err != nil {
			return pc.Fail(fmt.Errorf("replica %d: %w", i, err))
		}
	}
	return nil
}

func (p *PostgreSQLProvisioner) stageBackup(ctx context.Context, req domain.ProvisioningRequest, projectID, namespace string, pc *ProvisionContext) error {
	pc.SetStage(domain.StageBackupConfiguration)
	pc.SetStep("apply scheduled backup")
	backup, err := k8s.BuildScheduledBackup(domain.NewInfraNames(projectID), namespace, req.Backup.Schedule)
	if err != nil {
		return pc.Fail(err)
	}
	if err := p.client.ApplyCRD(ctx, k8s.CNPGScheduledBackupGVR, namespace, backup); err != nil {
		return pc.Fail(fmt.Errorf("configure backup: %w", err))
	}
	return nil
}

// Pause hibernates the project's CNPG cluster declaratively
// (cnpg.io/hibernation: "on"). The operator performs a clean shutdown,
// deletes the pods and keeps the PVCs, so spec.instances (and the
// excalibase.io/tier-instances annotation) stay untouched and the
// cluster comes back at its tier size on Resume.
// Pause requests hibernation and then waits until the namespace holds no
// running database pod. Setting the annotation only asks the operator to
// shut down; a project recorded PAUSED while its pods are still Terminating
// is still consuming the CPU capacity admission plans against.
func (p *PostgreSQLProvisioner) Pause(ctx context.Context, namespace, projectID string) error {
	// A hibernated cluster cannot be backed up: stop the nightly run first.
	if err := k8s.SetScheduledBackupSuspended(ctx, p.client, namespace, projectID, true); err != nil {
		return err
	}
	if err := p.setHibernation(ctx, namespace, projectID, hibernationOn); err != nil {
		// Still running: hand the nightly backup back rather than leave it off.
		if undoErr := k8s.SetScheduledBackupSuspended(context.WithoutCancel(ctx), p.client, namespace, projectID, false); undoErr != nil {
			return errors.Join(err, fmt.Errorf("restore nightly backup: %w", undoErr))
		}
		return err
	}
	return p.pausePoller.WaitUntilClear(ctx, "database pods in "+namespace,
		func(ctx context.Context) ([]string, error) { return p.runningDatabasePods(ctx, namespace) })
}

// WorkloadStopped reports whether the namespace still runs a database pod.
// A Terminating pod counts as running: it still holds its resource requests
// and the database may still be shutting down.
func (p *PostgreSQLProvisioner) WorkloadStopped(ctx context.Context, namespace, _ string) (bool, error) {
	pods, err := p.runningDatabasePods(ctx, namespace)
	if err != nil {
		return false, err
	}
	return len(pods) == 0, nil
}

// runningDatabasePods lists the database pods the namespace still carries.
// A pod in Terminating is returned like any other: it exists, so it still
// holds its resource requests.
func (p *PostgreSQLProvisioner) runningDatabasePods(ctx context.Context, namespace string) ([]string, error) {
	pods, err := p.client.GetPods(ctx, namespace, cnpgPodSelector)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(pods))
	for _, pod := range pods {
		names = append(names, pod.Name)
	}
	return names, nil
}

// Resume clears the hibernation annotation and blocks until the
// operator reports a ready primary, bounded by resumeTimeout. A
// timeout returns an error but leaves the annotation off: the
// operator keeps recovering the cluster while the project stays in
// RESUMING for the operator to inspect.
func (p *PostgreSQLProvisioner) Resume(ctx context.Context, namespace, projectID string) error {
	if err := p.setHibernation(ctx, namespace, projectID, hibernationOff); err != nil {
		return err
	}
	if err := p.waitForClusterReady(ctx, namespace, domain.NewInfraNames(projectID).PostgresCluster()); err != nil {
		return err
	}
	// Only once the primary serves: a backup fired at a cluster still coming
	// back would fail like one fired at a hibernated cluster.
	return k8s.SetScheduledBackupSuspended(ctx, p.client, namespace, projectID, false)
}

// setHibernation flips the hibernation annotation, re-reading the Cluster and
// trying again when the API server refuses the write on a stale
// resourceVersion. The operator writes the same object throughout a pause and
// a resume, so losing that race is ordinary rather than exceptional — a
// conflict says nothing about the cluster, only that our copy was old. A
// conflict that never clears is still a failure: the annotation was not set,
// so neither a pause nor a resume may be reported as started.
func (p *PostgreSQLProvisioner) setHibernation(ctx context.Context, namespace, projectID, value string) error {
	clusterName := domain.NewInfraNames(projectID).PostgresCluster()
	var err error
	for attempt := 0; attempt < hibernationFlipAttempts; attempt++ {
		if err = p.flipHibernation(ctx, namespace, clusterName, value); err == nil {
			return nil
		}
		if !apierrors.IsConflict(err) {
			return err
		}
	}
	return err
}

// hibernationFlipAttempts bounds the read-modify-write retries. Each attempt
// reads the object afresh, so the only way to keep conflicting is an operator
// writing faster than we can submit; a handful of tries separates that from
// the ordinary single lost race.
const hibernationFlipAttempts = 5

func (p *PostgreSQLProvisioner) flipHibernation(ctx context.Context, namespace, clusterName, value string) error {
	cluster, err := p.client.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, clusterName)
	if err != nil {
		return fmt.Errorf("get cluster for hibernation=%s: %w", value, err)
	}
	annotations := cluster.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[hibernationAnnotation] = value
	cluster.SetAnnotations(annotations)
	if err := p.client.UpdateCRD(ctx, k8s.CNPGClusterGVR, namespace, cluster); err != nil {
		return fmt.Errorf("update cluster hibernation=%s: %w", value, err)
	}
	return nil
}

// waitForClusterReady polls the Cluster status until the primary is
// ready. CNPG leaves status.phase at "Cluster in healthy state" while
// hibernated, so the phase is not a usable signal: readiness is
// status.readyInstances >= 1 with the hibernation condition cleared.
func (p *PostgreSQLProvisioner) waitForClusterReady(ctx context.Context, namespace, clusterName string) error {
	deadline := time.Now().Add(p.resumeTimeout)
	for time.Now().Before(deadline) {
		cluster, err := p.client.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, clusterName)
		if err == nil && clusterPrimaryReady(cluster) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(p.resumePoll):
		}
	}
	return fmt.Errorf("cluster %s did not become ready within %v after resume", clusterName, p.resumeTimeout)
}

func clusterPrimaryReady(cluster *unstructured.Unstructured) bool {
	ready, _, _ := unstructured.NestedInt64(cluster.Object, "status", "readyInstances")
	return ready >= 1 && !clusterHibernated(cluster)
}

func clusterHibernated(cluster *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(cluster.Object, "status", "conditions")
	for _, raw := range conditions {
		condition, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if condition["type"] == hibernationCondition && condition["status"] == "True" {
			return true
		}
	}
	return false
}

// Deprovision tears the project's Kubernetes resources down and returns only
// once their removal is observed. Order matters: the CNPG Cluster goes first
// and is waited out, because deleting the namespace under a live Cluster
// leaves the operator's finalizers wedged on objects that are already gone.
// Every step reports its own error — a submitted delete request is not proof
// that anything was removed.
func (p *PostgreSQLProvisioner) Deprovision(ctx context.Context, namespace, projectID string) error {
	// A retry after the namespace delete began: Kubernetes is removing its
	// contents, and provisioning's rights in it went with its role binding.
	deleting, err := p.client.NamespaceDeleting(ctx, namespace)
	if err != nil {
		return err
	}
	if deleting {
		return p.waitForNamespaceGone(ctx, namespace)
	}
	// Stop the tenant watchers first so replication ends cleanly and no
	// surviving pod keeps publishing while the database is torn down.
	if err := p.stopWatchers(ctx, namespace); err != nil {
		return err
	}
	cluster := domain.NewInfraNames(projectID).PostgresCluster()
	if err := p.deleteClusterAndWait(ctx, namespace, cluster); err != nil {
		return err
	}
	if err := p.client.ForceDeleteClusterPods(ctx, namespace, cluster); err != nil {
		return err
	}
	return p.deleteNamespaceAndWait(ctx, namespace)
}

// deleteArchiveStores deletes the project's backup ObjectStore and the one
// each major upgrade added (k8s.ArchiveObjectStoreName). The objects in the
// bucket are not touched here.
func (p *PostgreSQLProvisioner) deleteArchiveStores(ctx context.Context, namespace, projectID string) error {
	names := []string{k8s.BackupObjectStoreName(domain.NewInfraNames(projectID))}
	stores, err := p.client.ListCRDs(ctx, k8s.ObjectStoreGVR, namespace)
	if err != nil {
		return fmt.Errorf("list backup object stores: %w", err)
	}
	for _, store := range stores {
		if strings.HasPrefix(store.GetName(), k8s.BackupObjectStoreName(domain.NewInfraNames(projectID))+"-pg") {
			names = append(names, store.GetName())
		}
	}
	for _, name := range names {
		if err := p.client.DeleteCRD(ctx, k8s.ObjectStoreGVR, namespace, name); err != nil {
			return fmt.Errorf("delete backup object store %s: %w", name, err)
		}
	}
	return nil
}

func (p *PostgreSQLProvisioner) deleteClusterAndWait(ctx context.Context, namespace, cluster string) error {
	if err := p.client.DeleteCRD(ctx, k8s.CNPGClusterGVR, namespace, cluster); err != nil {
		return fmt.Errorf("delete database cluster %s: %w", cluster, err)
	}
	return p.deletionPoller.WaitUntilClear(ctx, "database cluster "+cluster,
		func(ctx context.Context) ([]string, error) {
			exists, err := p.client.CRDExists(ctx, k8s.CNPGClusterGVR, namespace, cluster)
			if err != nil || !exists {
				return nil, err
			}
			return []string{cluster}, nil
		})
}

func (p *PostgreSQLProvisioner) deleteNamespaceAndWait(ctx context.Context, namespace string) error {
	if err := p.client.DeleteNamespace(ctx, namespace); err != nil {
		return fmt.Errorf("delete namespace %s: %w", namespace, err)
	}
	return p.waitForNamespaceGone(ctx, namespace)
}

func (p *PostgreSQLProvisioner) waitForNamespaceGone(ctx context.Context, namespace string) error {
	return p.deletionPoller.WaitUntilClear(ctx, "namespace "+namespace,
		func(ctx context.Context) ([]string, error) { return p.namespaceRemnants(ctx, namespace) })
}

// namespaceRemnants lists what the namespace still carries. Pods and PVCs are
// checked alongside the namespace object itself: a Terminating pod still
// holds its CPU request, which is the number capacity admission plans new
// projects against, and a surviving claim still holds its volume.
func (p *PostgreSQLProvisioner) namespaceRemnants(ctx context.Context, namespace string) ([]string, error) {
	return namespaceRemnants(ctx, p.client, namespace)
}

func namespaceRemnants(ctx context.Context, client k8s.KubeClient, namespace string) ([]string, error) {
	var left []string
	exists, err := client.NamespaceExists(ctx, namespace)
	if err != nil {
		return nil, err
	}
	if exists {
		left = append(left, "namespace/"+namespace)
	}
	pods, err := client.GetPods(ctx, namespace, "")
	if err != nil {
		return nil, err
	}
	for _, pod := range pods {
		left = append(left, "pod/"+pod.Name)
	}
	pvcs, err := client.ListPVCs(ctx, namespace)
	if err != nil {
		return nil, err
	}
	for _, pvc := range pvcs {
		left = append(left, "pvc/"+pvc)
	}
	return left, nil
}

func (p *PostgreSQLProvisioner) GetStatus(ctx context.Context, namespace, projectID string) (*ProvisioningStatus, error) {
	ready, err := p.client.IsPodReady(ctx, namespace, domain.NewInfraNames(projectID).PostgresPrimaryPod())
	if err != nil {
		return &ProvisioningStatus{Phase: "Unknown", Message: err.Error()}, nil
	}
	if ready {
		return &ProvisioningStatus{Phase: "Running", Ready: true}, nil
	}
	return &ProvisioningStatus{Phase: "Pending", Ready: false}, nil
}

func (p *PostgreSQLProvisioner) ConfigureBackup(ctx context.Context, namespace, projectID, schedule string, retention int) error {
	backup, err := k8s.BuildScheduledBackup(domain.NewInfraNames(projectID), namespace, schedule)
	if err != nil {
		return err
	}
	// A schedule on a hibernated cluster starts suspended, whether or not
	// one existed before.
	suspended, err := k8s.ClusterHibernated(ctx, p.client, namespace, domain.NewInfraNames(projectID))
	if err != nil {
		return err
	}
	if suspended {
		if err := unstructured.SetNestedField(backup.Object, true, "spec", "suspend"); err != nil {
			return err
		}
	}
	return k8s.UpsertCRD(ctx, p.client, k8s.CNPGScheduledBackupGVR, namespace, backup)
}

// WatcherSpec carries everything the per-project CDC watcher needs: its
// replication role on the tenant database and its own NATS bus identity.
type WatcherSpec struct {
	Namespace string
	ProjectID string
	DBName    string
	// Username is the cdc_watcher Postgres role.
	Username string
	// NatsUser/NatsPassword are the project-scoped bus credential minted by
	// the control plane (EXC-324). Blank leaves the watcher unauthenticated,
	// which is accepted because NATS does not check credentials.
	NatsUser     string
	NatsPassword string
	// ClientCert is cdc_watcher's login; pg_hba refuses it a password.
	ClientCert tenantcert.Material
	// Host, Port and Password reach a single host's database, which serves
	// no TLS: there cdc_watcher logs in with its password (EXC-612).
	Host     string
	Port     int
	Password string
}

// WatcherComponentLabel marks a pod as a tenant CDC watcher: the platform
// chart's NATS network policy admits tenant pods to the bus only with it. Set
// here, never by a tenant; app pods carry component=app.
const (
	WatcherComponentLabel = "excalibase.io/component"
	WatcherComponentValue = "cdc-watcher"
)

// DeployWatcher installs the per-project CDC watcher Helm chart with inline
// cdc_watcher credentials. Must be called AFTER the role exists (after
// createProjectRoles). Soft-fails: logs WARN if the chart install errors so
// provisioning still completes.
func (p *PostgreSQLProvisioner) DeployWatcher(ctx context.Context, spec WatcherSpec) error {
	if p.watcherChartPath == "" {
		return nil
	}
	if p.watcherImage == "" {
		return fmt.Errorf("WATCHER_IMAGE is not set; refusing to run a tenant watcher on an unpinned image")
	}
	repository, tag, err := splitImageReference(p.watcherImage)
	if err != nil {
		return fmt.Errorf("WATCHER_IMAGE: %w", err)
	}
	if err := p.storeWatcherCertificate(ctx, spec); err != nil {
		return err
	}
	values := watcherValues(spec, repository, tag)
	if err := p.client.ApplyHelmChart(ctx, spec.Namespace, watcherReleaseName, p.watcherChartPath, values); err != nil {
		log.Printf("WARN: watcher deployment failed for %s: %v", spec.ProjectID, err)
		return err
	}
	return nil
}

// watcherValues are the chart values every tenant watcher shares: the row
// watcher's replication of the project's database, its project-scoped bus
// identity, the label NATS admits, its size, image and certificate.
func watcherValues(spec WatcherSpec, repository, tag string) map[string]interface{} {
	namespace, projectID, dbName := spec.Namespace, spec.ProjectID, spec.DBName
	values := map[string]interface{}{
		"postgres": map[string]interface{}{
			"enabled":           true,
			"url":               watcherReplicationURL(projectID, namespace, dbName),
			"username":          spec.Username,
			"password":          "",
			"slotName":          "cdc_watcher",
			"publicationName":   "cdc_watcher_pub",
			"createSlot":        true,
			"createPublication": false,
			"captureDdl":        false,
		},
		"nats": map[string]interface{}{
			"url":           "nats://nats.excalibase-platform.svc.cluster.local:4222",
			"streamName":    "CDC",
			"subjectPrefix": fmt.Sprintf("cdc.%s", projectID),
			"enabled":       true,
			// Project-scoped bus credential. The chart puts these in a
			// Secret in the tenant namespace; they never appear in the
			// rendered Deployment manifest.
			"username": spec.NatsUser,
			"password": spec.NatsPassword,
			// Replies to this watcher's JetStream publishes land under a
			// prefix only it may subscribe to (natsauth.PermissionsFor).
			"inboxPrefix": natsauth.InboxPrefixFor(spec.NatsUser),
		},
		"podLabels": map[string]interface{}{WatcherComponentLabel: WatcherComponentValue},
		"resources": map[string]interface{}{
			"limits":   map[string]interface{}{"cpu": "200m", "memory": "256Mi"},
			"requests": map[string]interface{}{"cpu": "50m", "memory": "128Mi"},
		},
		"image": map[string]interface{}{
			"repository": repository,
			"tag":        tag,
			"pullPolicy": "IfNotPresent",
		},
	}
	maps.Copy(values, watcherTLSValues(spec))
	return values
}

func (p *PostgreSQLProvisioner) waitForPodReady(ctx context.Context, namespace, pod string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ready, err := p.client.IsPodReady(ctx, namespace, pod)
		if err == nil && ready {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	return fmt.Errorf("pod %s did not become ready within %v", pod, timeout)
}

func (p *PostgreSQLProvisioner) extractCredentials(ctx context.Context, namespace, secretName, projectID string) (*ProvisioningResult, error) {
	// Poll for secret with retries, respecting context cancellation.
	var secretData map[string][]byte
	var err error
	for i := 0; i < 30; i++ {
		secretData, err = p.client.GetSecret(ctx, namespace, secretName)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("secret %s not found (context cancelled): %w", secretName, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
	if err != nil {
		return nil, fmt.Errorf("secret %s not found: %w", secretName, err)
	}

	dbName := string(secretData["dbname"])
	if dbName == "" {
		dbName = "app"
	}

	return &ProvisioningResult{
		Host:         domain.NewInfraNames(projectID).PostgresService("rw") + "." + namespace + ".svc.cluster.local",
		ReadOnlyHost: domain.NewInfraNames(projectID).PostgresService("r") + "." + namespace + ".svc.cluster.local",
		Port:         5432,
		DatabaseName: dbName,
		Username:     string(secretData["username"]),
		Password:     string(secretData["password"]),
		SSLMode:      "require",
	}, nil
}

// RemoveDatabase deletes a project's database from a namespace it shares with
// the project's apps (EXC-426): the watcher, the backup schedule, the cluster
// (waited out, with its volumes), the object store and the Secrets and
// Service the provisioner made beside it. Every step is idempotent, so it
// serves both a failed add's rollback and the recovery of an interrupted one.
func (p *PostgreSQLProvisioner) RemoveDatabase(ctx context.Context, namespace, projectID string) error {
	if err := p.stopWatchers(ctx, namespace); err != nil {
		return err
	}
	if err := p.client.DeleteCRD(ctx, k8s.CNPGScheduledBackupGVR, namespace, domain.NewInfraNames(projectID).ScheduledBackup()); err != nil {
		return fmt.Errorf("delete scheduled backup: %w", err)
	}
	cluster := domain.NewInfraNames(projectID).PostgresCluster()
	if err := p.deleteClusterAndWait(ctx, namespace, cluster); err != nil {
		return err
	}
	if err := p.client.ForceDeleteClusterPods(ctx, namespace, cluster); err != nil {
		return err
	}
	if err := p.deleteArchiveStores(ctx, namespace, projectID); err != nil {
		return err
	}
	for _, secret := range []string{k8s.BackupCredentialsSecretName, k8s.DocumentDBCredentialSecretName(domain.NewInfraNames(projectID)), WatcherTLSSecretName(projectID)} {
		if err := p.client.DeleteSecret(ctx, namespace, secret); err != nil {
			return err
		}
	}
	return p.client.DeletePublicDBService(ctx, namespace, k8s.DocumentDBServiceName(domain.NewInfraNames(projectID)))
}

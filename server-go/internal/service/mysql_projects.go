package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// MySQL projects on MOCO (ADR 0041). The lifecycle a MySQL project shares
// with Postgres (create, status, pause, resume, delete) goes through the
// provisioner factory; what differs lives here.

// ErrNotForMySQL refuses an operation that only a Postgres project has.
var ErrNotForMySQL = errors.New("not available for MySQL projects")

// ErrMySQLBackupScheduleFixed refuses a schedule in a MySQL request: the plan
// sets it, and the interval is how far back a restore can reach.
var ErrMySQLBackupScheduleFixed = errors.New("MySQL backups run once a day on every plan, with the binary logs between them kept for a point-in-time restore; remove backup.schedule")

// validateMySQLDatabaseRequest checks the settings a MySQL database is
// created with: a catalogued version (or none, for the newest) and nothing
// that only Postgres has.
func validateMySQLDatabaseRequest(req domain.ProvisioningRequest) error {
	if strings.TrimSpace(req.PostgresVersion) != "" {
		return fmt.Errorf("postgresVersion does not apply to a MySQL project; name mysqlVersion (supported: %s)",
			strings.Join(config.MySQLVersions(), ", "))
	}
	if req.MySQLVersion != "" {
		if _, err := config.MySQLImage(req.MySQLVersion); err != nil {
			return err
		}
	}
	if req.DocumentDB {
		return fmt.Errorf("DocumentDB is %w", ErrNotForMySQL)
	}
	if len(req.Parameters) > 0 {
		return fmt.Errorf("parameters are Postgres settings; they are %w", ErrNotForMySQL)
	}
	if req.Backup != nil && strings.TrimSpace(req.Backup.Schedule) != "" {
		return ErrMySQLBackupScheduleFixed
	}
	if req.DatabaseName != "" {
		if err := domain.ValidateMySQLDatabaseName(req.DatabaseName); err != nil {
			return err
		}
	}
	return validateOwnerAndTags(req)
}

// mysqlVersionOf is the version a validated MySQL request is created on.
func mysqlVersionOf(req domain.ProvisioningRequest) string {
	if req.MySQLVersion == "" {
		return config.DefaultMySQLVersion()
	}
	return strings.TrimSpace(req.MySQLVersion)
}

func (s *ProvisioningService) mysqlProvisioner() (*provisioner.MySQLProvisioner, error) {
	if s.factory == nil {
		return nil, fmt.Errorf("unsupported database type: %s", domain.MySQL)
	}
	prov, ok := s.factory.Get(domain.MySQL)
	if !ok {
		return nil, fmt.Errorf("unsupported database type: %s", domain.MySQL)
	}
	mysql, ok := prov.(*provisioner.MySQLProvisioner)
	if !ok {
		return nil, fmt.Errorf("unsupported database type: %s", domain.MySQL)
	}
	return mysql, nil
}

// mysqlServer is what the platform runs on a project's mysqld, on MOCO or on
// a single host.
type mysqlServer interface {
	EnsurePlatformUsers(ctx context.Context, namespace, projectID, database string, passwords provisioner.MySQLPasswords) error
	// ForgetEndUserSessions ends what a restored copy's end users were issued
	// by the source project (EXC-635).
	ForgetEndUserSessions(ctx context.Context, namespace, projectID string) error
	// RunAccessSQL runs the platform's own statements and answers what they printed.
	RunAccessSQL(ctx context.Context, namespace, projectID, statements string) (string, error)
	SetUserPassword(ctx context.Context, namespace, projectID, user, password string) error
	// EndUserSessions ends a user's sessions on every copy, a replica once it
	// has applied the change that preceded the call (EXC-675).
	EndUserSessions(ctx context.Context, namespace, projectID, user string) error
	RemoveDatabase(ctx context.Context, namespace, projectID string) error
	// ServerCA is the CA the project's server certificate is signed by.
	ServerCA(ctx context.Context, namespace, projectID string) (string, error)
	// ServerCertificateExpiry is when the server certificate runs out.
	ServerCertificateExpiry(ctx context.Context, namespace, projectID string) (time.Time, error)
	// ReloadTLS has the running server read a renewed certificate.
	ReloadTLS(ctx context.Context, namespace, projectID string) error
	// GrantQueryStats lets the platform login read the statement digests (EXC-654).
	GrantQueryStats(ctx context.Context, namespace, projectID string) error
	// RequireCommit is nil when the primary can commit now, ErrCopiesNotReady while copies are being added.
	RequireCommit(ctx context.Context, namespace, projectID string) error
}

var (
	_ mysqlServer = (*provisioner.MySQLProvisioner)(nil)
	_ mysqlServer = (*provisioner.DockerMySQLProvisioner)(nil)
)

// mysqlServerOf is the provisioner that runs this installation's MySQL.
func (s *ProvisioningService) mysqlServerOf() (mysqlServer, error) {
	if s.factory == nil {
		return nil, fmt.Errorf("unsupported database type: %s", domain.MySQL)
	}
	prov, ok := s.factory.Get(domain.MySQL)
	if !ok {
		return nil, fmt.Errorf("unsupported database type: %s", domain.MySQL)
	}
	server, ok := prov.(mysqlServer)
	if !ok {
		return nil, fmt.Errorf("unsupported database type: %s", domain.MySQL)
	}
	return server, nil
}

// MySQLProvisioner is the MOCO provisioner, or nil where MySQL is not served.
func (s *ProvisioningService) MySQLProvisioner() *provisioner.MySQLProvisioner {
	mysql, err := s.mysqlProvisioner()
	if err != nil {
		return nil
	}
	return mysql
}

// SingleHostMySQL is the single host's MySQL provisioner, or nil elsewhere.
func (s *ProvisioningService) SingleHostMySQL() *provisioner.DockerMySQLProvisioner {
	server, err := s.mysqlServerOf()
	if err != nil {
		return nil
	}
	mysql, _ := server.(*provisioner.DockerMySQLProvisioner)
	return mysql
}

// MySQLWorkReader reads MySQL projects' client work on this installation, or
// is nil where MySQL is not served.
func (s *ProvisioningService) MySQLWorkReader() MySQLWorkReader {
	server, err := s.mysqlServerOf()
	if err != nil {
		return nil
	}
	reader, _ := server.(MySQLWorkReader)
	return reader
}

// creates reports whether a new database of this engine may be created.
func (s *ProvisioningService) creates(dbType domain.DatabaseType) bool {
	if dbType == domain.MySQL && s.mysqlCreationClosed {
		return false
	}
	_, ok := s.factory.Get(dbType)
	return ok
}

// CloseMySQLCreation refuses new MySQL projects, for an installation without
// the MySQL operator.
func (s *ProvisioningService) CloseMySQLCreation() { s.mysqlCreationClosed = true }

// requirePostgres refuses a Postgres-only cluster operation on any other engine.
func requirePostgres(inst *domain.DatabaseInstance) error {
	if inst.DBType == domain.MySQL {
		return ErrNotForMySQL
	}
	return nil
}

// MySQLUpgradeUnfinishedFormat is what a project says when an upgrade's rollout was not seen complete (EXC-1241).
const MySQLUpgradeUnfinishedFormat = "The upgrade to MySQL %s has not finished. Press \"Upgrade to newest patch\" again to continue; " +
	"if it fails again, write to support."

const errRecordMySQL = "record mysql %s: %w"

// mysqlUpgradeNotePrefix marks that sentence on a row, for whatever replaces or removes it.
const mysqlUpgradeNotePrefix = "The upgrade to MySQL "

// noteUnfinishedMySQLUpgrade says on the project that the move from `from` to version did not finish. A row
// that moved on meanwhile is left as it is.
func (s *ProvisioningService) noteUnfinishedMySQLUpgrade(projectID, from, version string) {
	current, err := s.store.FindByProjectID(projectID)
	if err == nil && current != nil && current.MySQLVersion == from && current.Status == string(domain.StatusActive) {
		current.FailureReason = fmt.Sprintf(MySQLUpgradeUnfinishedFormat, version)
		err = s.store.UpdateIfStatus(current, current.Status)
	}
	if err != nil {
		log.Printf("ERROR: mysql upgrade of %s: record that it did not finish: %v", projectID, err)
	}
}

// dropMySQLUpgradeNote takes the sentence off a row about to be written.
func dropMySQLUpgradeNote(inst *domain.DatabaseInstance) bool {
	if !strings.HasPrefix(inst.FailureReason, mysqlUpgradeNotePrefix) {
		return false
	}
	inst.FailureReason = ""
	return true
}

// upgradeMySQL moves a MySQL project onto a later catalogue version of its
// series. The new image is pinned now; the rolling restart is followed in the
// background, and the version is recorded once every server runs it.
func (s *ProvisioningService) upgradeMySQL(ctx context.Context, projectID, version string) error {
	inst, release, err := s.holdProject(ctx, projectID, OperationUpgrade, requireActive)
	if err != nil {
		return err
	}
	image, err := mysqlUpgradeImage(inst, version)
	if err != nil || inst.MySQLVersion == version {
		// Already there: the same call is how a client converges.
		release()
		return err
	}
	if dropMySQLUpgradeNote(inst) {
		if err := s.store.UpdateIfStatus(inst, inst.Status); err != nil {
			release()
			return fmt.Errorf(errRecordMySQL, version, err)
		}
	}
	if inst.DeploymentMode == domain.ModeDocker {
		return s.upgradeSingleHostMySQL(ctx, inst, release, version, image)
	}
	defer release()
	mysql, err := s.mysqlProvisioner()
	if err != nil {
		return err
	}
	if err := mysql.PinImage(ctx, inst.Namespace, projectID, image); err != nil {
		return err
	}
	namespace, from := inst.Namespace, inst.MySQLVersion
	s.startInBackground(func() {
		if err := mysql.AwaitImage(context.WithoutCancel(ctx), namespace, projectID, image); err != nil {
			// The row keeps the old version, so asking again follows the same rollout.
			log.Printf("WARN: mysql upgrade of %s to %s not observed complete: %v", projectID, version, err)
			s.noteUnfinishedMySQLUpgrade(projectID, from, version)
			return
		}
		if err := s.recordMySQLRollout(projectID, from, version); err != nil {
			log.Printf("ERROR: mysql upgrade of %s: %v", projectID, err)
		}
	})
	return nil
}

// recordMySQLRollout records a rollout seen complete. The row is read again, and one that another upgrade
// has moved off from meanwhile is left as it is.
func (s *ProvisioningService) recordMySQLRollout(projectID, from, version string) error {
	current, err := s.store.FindByProjectID(projectID)
	if err != nil {
		return fmt.Errorf(errRecordMySQL, version, err)
	}
	if current == nil || current.MySQLVersion != from {
		return nil
	}
	return s.recordMySQLVersion(current, version)
}

// mysqlUpgradeImage is the catalogue image of version, refused unless it is
// a move within the project's series.
func mysqlUpgradeImage(inst *domain.DatabaseInstance, version string) (string, error) {
	if inst.MySQLVersion == version {
		return "", nil
	}
	if err := config.MySQLUpgradeAllowed(inst.MySQLVersion, version); err != nil {
		return "", err
	}
	return config.MySQLImage(version)
}

// upgradeSingleHostMySQL recreates the container on image over the project's
// data and port, in the background and under the project's hold, and records
// the version once mysqld answers on it (EXC-592).
func (s *ProvisioningService) upgradeSingleHostMySQL(ctx context.Context, inst *domain.DatabaseInstance, release func(), version, image string) error {
	mysql := s.SingleHostMySQL()
	if mysql == nil {
		release()
		return fmt.Errorf("unsupported database type: %s", domain.MySQL)
	}
	plan, err := s.planOf(ctx, inst)
	if err != nil {
		release()
		return err
	}
	s.startInBackground(func() {
		defer release()
		ctx := context.WithoutCancel(ctx)
		if err := mysql.ReplaceImage(ctx, inst.ProjectID, image, plan); err != nil {
			log.Printf("ERROR: mysql upgrade of %s to %s: %v", inst.ProjectID, version, err)
			s.restoreMySQLImage(ctx, mysql, inst, plan)
			s.noteUnfinishedMySQLUpgrade(inst.ProjectID, inst.MySQLVersion, version)
			return
		}
		// The row is read again: it may have moved on while the image changed.
		current, err := s.store.FindByProjectID(inst.ProjectID)
		if err == nil && current == nil {
			err = ErrProjectNotFound
		}
		if err == nil {
			err = s.recordMySQLVersion(current, version)
		}
		if err != nil {
			log.Printf("ERROR: mysql upgrade of %s: %v", inst.ProjectID, err)
		}
	})
	return nil
}

// restoreMySQLImage puts the project back on the image it ran before an
// upgrade that did not complete, over the same data and port.
func (s *ProvisioningService) restoreMySQLImage(ctx context.Context, mysql *provisioner.DockerMySQLProvisioner, inst *domain.DatabaseInstance, plan config.TierConfig) {
	previous, err := config.MySQLImage(inst.MySQLVersion)
	if err == nil {
		err = mysql.ReplaceImage(ctx, inst.ProjectID, previous, plan)
	}
	if err != nil {
		log.Printf("ERROR: mysql %s could not be put back on %s after a failed upgrade: %v", inst.ProjectID, inst.MySQLVersion, err)
	}
}

// planOf is the plan the project's organisation is on.
func (s *ProvisioningService) planOf(ctx context.Context, inst *domain.DatabaseInstance) (config.TierConfig, error) {
	tier, err := s.orgTier(ctx, inst.OrgID)
	if err != nil {
		return config.TierConfig{}, err
	}
	return s.tierConfig(ctx, tier)
}

func (s *ProvisioningService) recordMySQLVersion(inst *domain.DatabaseInstance, version string) error {
	previous := inst.MySQLVersion
	inst.MySQLVersion = version
	dropMySQLUpgradeNote(inst)
	if err := s.store.UpdateIfStatus(inst, inst.Status); err != nil {
		inst.MySQLVersion = previous
		return fmt.Errorf(errRecordMySQL, version, err)
	}
	return nil
}

// applyMySQLTier moves a MySQL project onto its organisation's plan: more
// instances (never fewer), resources, disk and settings. The change is
// reserved and recorded now; the scale-up is followed in the background.
func (s *ProvisioningService) applyMySQLTier(ctx context.Context, inst *domain.DatabaseInstance, orgTier domain.TierType, tierPlan config.TierConfig) error {
	plan, err := config.MySQLPlan(tierPlan)
	if err != nil {
		return err
	}
	if err := s.RequireNodeCount(ctx, orgTier, plan.Instances); err != nil {
		return err
	}
	mysql, err := s.mysqlProvisioner()
	if err != nil {
		return err
	}
	putBack, err := s.reserveResize(ctx, inst, tierPlan, planDiskOf(inst, tierPlan))
	if err != nil {
		return err
	}
	if err := s.reserveMySQLPlan(ctx, inst, mysql, orgTier, plan); err != nil {
		putBack()
		return started(err)
	}
	previous, previousSchedule := inst.Tier, inst.BackupSchedule
	if err := s.moveMySQLBackupPlan(ctx, inst, mysql, orgTier, plan); err != nil {
		putBack()
		return started(err)
	}
	inst.Tier = orgTier
	if err := s.store.UpdateIfStatus(inst, inst.Status); err != nil {
		inst.Tier, inst.BackupSchedule = previous, previousSchedule
		putBack()
		return started(fmt.Errorf("record the %s plan: %w", orgTier, err))
	}
	namespace, projectID, instances := inst.Namespace, inst.ProjectID, plan.Instances
	s.startInBackground(func() {
		if err := mysql.AwaitServing(context.WithoutCancel(ctx), namespace, projectID, instances); err != nil {
			log.Printf("WARN: %s on the %s plan not observed serving: %v", projectID, orgTier, err)
		}
	})
	return nil
}

// reserveMySQLPlan writes the plan onto the cluster while the storage it adds
// is held in the platform's budget, recording the disk first.
func (s *ProvisioningService) reserveMySQLPlan(ctx context.Context, inst *domain.DatabaseInstance,
	mysql *provisioner.MySQLProvisioner, orgTier domain.TierType, plan config.TierConfig) error {
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return fmt.Errorf(errGetCRDFmt, err)
	}
	disk, err := s.planMySQLDisk(ctx, inst, cluster, plan)
	if err != nil {
		return err
	}
	if err := s.requireMySQLDiskGrowth(ctx, inst, cluster, disk); err != nil {
		return err
	}
	next, err := k8s.WithMySQLTier(cluster, plan, disk)
	if err != nil {
		return err
	}
	before, err := k8s.MySQLClusterStorageBytes(cluster)
	if err != nil {
		return err
	}
	after, err := k8s.MySQLClusterStorageBytes(next)
	if err != nil {
		return err
	}
	apply := func() error {
		// Read again while the storage is held: another change may have taken the room (EXC-1191).
		if err := s.requireMySQLDiskGrowth(ctx, inst, cluster, disk); err != nil {
			return err
		}
		return s.growDisk(ctx, inst, disk, func() error {
			return mysql.SetPlan(ctx, inst.Namespace, inst.ProjectID, plan, disk)
		})
	}
	if err := s.storageBudget.Reserve(ctx, after-before, "moving the MySQL database onto the "+string(orgTier)+" plan", apply); err != nil {
		return fmt.Errorf("apply the %s plan to the cluster: %w", orgTier, err)
	}
	return nil
}

// planMySQLDisk is the disk the plan gives: the current one when it is
// already at least the plan's start, else the plan's start, which the
// storage class must be able to grow to.
func (s *ProvisioningService) planMySQLDisk(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured,
	plan config.TierConfig) (string, error) {
	current, err := k8s.MySQLPlanDisk(cluster)
	if err != nil {
		return "", err
	}
	start, err := resource.ParseQuantity(plan.StorageSize)
	if err != nil {
		return "", fmt.Errorf(planDiskFormat, plan.StorageSize, err)
	}
	if current.Cmp(start) >= 0 {
		return current.String(), nil
	}
	if err := s.k8sClient.ClusterVolumesExpandable(ctx, inst.Namespace, cluster.GetName()); err != nil {
		return "", err
	}
	return plan.StorageSize, nil
}

// mysqlClusterSettings is the plan a MySQL cluster runs: its instances,
// resources and disk. It has no tunable Postgres settings.
func (s *ProvisioningService) mysqlClusterSettings(ctx context.Context, inst *domain.DatabaseInstance) (*ClusterSettings, error) {
	tier, err := s.tierConfig(ctx, inst.Tier)
	if err != nil {
		return nil, err
	}
	orgTier, err := s.orgTier(ctx, inst.OrgID)
	if err != nil {
		return nil, err
	}
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return nil, fmt.Errorf(errGetCRDFmt, err)
	}
	disk, err := k8s.MySQLPlanDisk(cluster)
	if err != nil {
		return nil, err
	}
	instances, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "replicas")
	cpu, memory := k8s.MySQLClusterResources(cluster)
	return &ClusterSettings{
		ProjectID: inst.ProjectID, Tier: inst.Tier, OrgTier: orgTier,
		StorageSize: disk.String(), StorageStart: tier.StorageSize, StorageLimit: tier.MaxStorageSize,
		Instances: instances, CopiesWaitingForRoom: s.copiesWaitingForRoom(ctx, inst, k8s.MySQLPodSelector(inst.Infra)), CPU: cpu, Memory: memory,
		Parameters: map[string]string{}, TunableParameters: []string{},
		CopiesFilling:  k8s.CopiesMarkOf(cluster) != k8s.CopiesSettled,
		DiskGrowFailed: s.diskGrowFailed(ctx, inst, "app.kubernetes.io/created-by=moco,app.kubernetes.io/instance="+cluster.GetName()),
	}, nil
}

// planDiskOf is the disk a MySQL plan change keeps reserved: the one recorded
// for the project, or the plan's start when none is.
func planDiskOf(inst *domain.DatabaseInstance, plan config.TierConfig) string {
	if inst.StorageSize != "" {
		return inst.StorageSize
	}
	return plan.StorageSize
}

package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// EXC-426: a project is a container of services, and a database is one of
// them. A project created without one holds its namespace, quota and org
// slot, and a database can be added later through the same pipeline a
// project with a database is created by.

var (
	// ErrDatabaseSettingsWithoutDatabase refuses a project created without a
	// database whose request still names database settings: one of the two
	// was not meant, and the platform does not guess which.
	ErrDatabaseSettingsWithoutDatabase = errors.New("a project without a database takes no database settings")
	// ErrNoDatabaseNeedsKubernetes refuses a project without a database on a
	// docker install: there the project is its database container, and there
	// is no namespace for apps to live in.
	ErrNoDatabaseNeedsKubernetes = errors.New("a project without a database needs the Kubernetes deployment mode")
	// ErrAddDatabaseRequest refuses an add-database request that carries
	// project fields or asks for no database.
	ErrAddDatabaseRequest = errors.New("adding a database takes only database settings")
	// ErrDatabaseRequestInvalid wraps a refusal of the database settings asked
	// for: an unknown major, DocumentDB where it is unavailable, parameters
	// beyond the plan.
	ErrDatabaseRequestInvalid = errors.New("invalid database settings")
)

// OperationAddDatabase is the lease an add-database holds for its whole build.
const OperationAddDatabase ProjectOperation = "database add"

// databaseSettingsNamed reports whether a request names anything about a
// database.
func databaseSettingsNamed(req domain.ProvisioningRequest) bool {
	return req.DBType != "" || strings.TrimSpace(req.PostgresVersion) != "" || req.MySQLVersion != "" || req.DocumentDB ||
		req.Backup != nil || req.Pooler != nil || req.Network != nil || req.Maintenance != nil ||
		len(req.Parameters) > 0 || req.StorageClass != "" || req.DatabaseName != "" ||
		req.MasterUsername != "" || req.ParameterGroup != ""
}

// provisionWithoutDatabase creates a project that holds no database: the row
// (the org slot, counted exactly like any other project) and a namespace
// fenced and capped the same way every project namespace is.
func (s *ProvisioningService) provisionWithoutDatabase(ctx context.Context, req domain.ProvisioningRequest) (*domain.ProvisioningResponse, error) {
	if err := validateProjectIdentity(req); err != nil {
		return nil, err
	}
	if databaseSettingsNamed(req) {
		return nil, ErrDatabaseSettingsWithoutDatabase
	}
	if s.deploymentMode() != domain.ModeK8s || s.k8sClient == nil {
		return nil, ErrNoDatabaseNeedsKubernetes
	}
	tierType, err := s.orgTier(ctx, req.OrgID)
	if err != nil {
		return nil, err
	}
	if err := s.EnsureOrgProjectCapacity(ctx, req.OrgID, tierType); err != nil {
		return nil, err
	}
	projectRef, err := s.generateUniqueProjectRef()
	if err != nil {
		return nil, err
	}
	inst := &domain.DatabaseInstance{
		ProjectID:      projectRef,
		Infra:          domain.NewInfraNames(projectRef),
		ProjectName:    req.ProjectName,
		OrgID:          req.OrgID,
		OwnerID:        req.OwnerID,
		Tier:           tierType,
		DeploymentMode: domain.ModeK8s,
		Namespace:      fmt.Sprintf("%s-%s", req.OrgID, projectRef),
		NoDatabase:     true,
		Status:         string(domain.StatusProvisioning),
		CurrentStage:   domain.StageNamespaceCreation,
		CreatedAt:      &domain.FlexTime{Time: time.Now()},
	}
	if err := s.createProjectRow(ctx, inst, tierType); err != nil {
		return nil, err
	}
	// The row is admitted: from here the caller only waits for the answer.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.buildLimit())
	defer cancel()
	if err := s.k8sClient.CreateProjectNamespace(ctx, inst.Namespace, inst.OrgID); err != nil {
		// A namespace that already existed is not this request's to remove.
		created := !apierrors.IsAlreadyExists(err)
		return s.failProjectWithoutDatabase(ctx, inst, "create namespace", err, created), nil
	}
	markProjectActive(inst)
	if err := s.store.Update(inst); err != nil {
		switch err = s.confirmActivation(inst, err, true); {
		case errors.Is(err, errActivationUnknown):
			return nil, err
		case err != nil:
			return s.failProjectWithoutDatabase(ctx, inst, "record project", err, true), nil
		}
	}
	s.announceProject(ctx, inst)
	return projectResponse(inst), nil
}

// failProjectWithoutDatabase removes the namespace a failed create made and
// leaves the row FAILED, the way a failed provision does.
func (s *ProvisioningService) failProjectWithoutDatabase(ctx context.Context, inst *domain.DatabaseInstance, step string, cause error, removeNamespace bool) *domain.ProvisioningResponse {
	log.Printf("project %s without a database failed at %s: %v", inst.ProjectID, step, cause)
	if removeNamespace {
		inst.RollbackLog = s.removeFailedProjectNamespace(ctx, inst.Namespace, cause.Error())
	}
	inst.Status = string(domain.StageFailed)
	inst.CurrentStage = domain.StageFailed
	inst.FailureStage = domain.StageNamespaceCreation
	inst.FailureStep = step
	inst.FailureReason = cause.Error()
	resp := s.saveProvisionFailure(inst)
	s.countWrittenFailure(metrics.OperationCreate, resp, cause)
	return resp
}

// removeFailedProjectNamespace deletes the namespace and answers with the
// rollback log, the record RetryFailedRollbacks works from if the delete failed.
func (s *ProvisioningService) removeFailedProjectNamespace(ctx context.Context, namespace, failure string) string {
	cleanupCtx, cancel := provisioner.CleanupContext(ctx)
	defer cancel()
	result := provisioner.CleanupResult{Name: deleteNamespaceCleanup(namespace), OK: true, ForFailure: failure}
	if err := s.k8sClient.DeleteNamespace(cleanupCtx, namespace); err != nil {
		log.Printf("ERROR: remove namespace %s of failed project: %v", namespace, err)
		result.OK, result.Error = false, err.Error()
	}
	encoded, err := provisioner.EncodeCleanupResults([]provisioner.CleanupResult{result})
	if err != nil {
		log.Printf("WARN: marshal rollback log: %v", err)
		return ""
	}
	return encoded
}

func projectResponse(inst *domain.DatabaseInstance) *domain.ProvisioningResponse {
	return &domain.ProvisioningResponse{
		ProjectID:     inst.ProjectID,
		ProjectName:   inst.ProjectName,
		Status:        inst.Status,
		CurrentStage:  inst.CurrentStage,
		Namespace:     inst.Namespace,
		Host:          inst.Host,
		Port:          inst.Port,
		DatabaseName:  inst.DatabaseName,
		FailureReason: inst.FailureReason,
		FailureStage:  inst.FailureStage,
		FailureStep:   inst.FailureStep,
		RollbackLog:   inst.RollbackLog,
		CreatedAt:     inst.CreatedAt,
		NoDatabase:    inst.NoDatabase,
	}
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

// AddDatabase gives a project created without a database its database. The
// request carries only database settings; the project's plan sizes it, and
// it is admitted, built and registered exactly as a project's database is at
// creation. The project already holds its org slot, so none is taken.
//
// A build that fails is rolled back resource by resource inside the
// project's namespace, and the project stays ACTIVE without a database, with
// the failure recorded, so its apps keep running and the add can be retried.
func (s *ProvisioningService) AddDatabase(ctx context.Context, projectID string, req domain.ProvisioningRequest) (*domain.ProvisioningResponse, error) {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return nil, err
	}
	if err := s.refuseBesideDatabaseOf(ctx, projectID); err != nil {
		return nil, err
	}
	// The caller waits for the answer but does not own the build or its lease.
	ctx = context.WithoutCancel(ctx)
	add, release, err := s.admitDatabaseAdd(ctx, projectID, req)
	if err != nil {
		return nil, err
	}
	defer release()
	return add.build(ctx)
}

// AddDatabaseInBackground admits the add as AddDatabase does and answers once
// the project is recorded as building its database (PROVISIONING); the build
// runs on, detached from the request, holding the project's lease until it
// ends. Its outcome is on the project: its database, or none and the failure
// named. A process that dies mid-build is recovered at the next start.
func (s *ProvisioningService) AddDatabaseInBackground(ctx context.Context, projectID string, req domain.ProvisioningRequest) (*domain.ProvisioningResponse, error) {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return nil, err
	}
	if err := s.refuseBesideDatabaseOf(ctx, projectID); err != nil {
		return nil, err
	}
	// The lease outlives this request, so it is not tied to the caller.
	ctx = context.WithoutCancel(ctx)
	add, release, err := s.admitDatabaseAdd(ctx, projectID, req)
	if err != nil {
		return nil, err
	}
	accepted := projectResponse(add.inst)
	s.startInBackground(func() {
		defer release()
		if _, err := add.build(ctx); err != nil {
			log.Printf("database add of %s did not finish: %v", projectID, err)
		}
	})
	return accepted, nil
}

// admitDatabaseAdd checks the add under the project's lease and records the
// project PROVISIONING. The caller builds the database and then releases.
func (s *ProvisioningService) admitDatabaseAdd(ctx context.Context, projectID string, req domain.ProvisioningRequest) (*admittedProject, func(), error) {
	if err := s.checkAddRequest(req); err != nil {
		return nil, nil, err
	}
	if _, ok := s.store.(storage.ProjectDatabaseStore); !ok {
		return nil, nil, errStoreCannotAddDatabase
	}
	inst, release, err := s.holdProject(ctx, projectID, OperationAddDatabase, requireActive)
	if err != nil {
		return nil, nil, err
	}
	add, err := s.startDatabaseAdd(ctx, inst, req, addAsItStands)
	if err != nil {
		release()
		return nil, nil, err
	}
	return add, add.holdUntilRegistered(release), nil
}

// addStart is the state the add's one write takes the row from.
type addStart struct {
	from        string
	maxProjects int // the plan's project limit, which only a failed project coming back is held to
}

// addAsItStands starts the add of a running project without a database.
var addAsItStands = addStart{from: string(domain.StatusActive)}

// startDatabaseAdd admits the database onto a held project and records it
// PROVISIONING, the failure of any earlier attempt cleared.
func (s *ProvisioningService) startDatabaseAdd(ctx context.Context, inst *domain.DatabaseInstance, req domain.ProvisioningRequest,
	start addStart) (*admittedProject, error) {
	if !inst.NoDatabase {
		return nil, fmt.Errorf("%w: %s", storage.ErrProjectHasDatabase, inst.ProjectID)
	}
	// Its namespace is about to go: the database would be built into it.
	if bareDeletionRecorded(inst) {
		return nil, fmt.Errorf("%w: %s", storage.ErrProjectDeleting, inst.ProjectID)
	}
	if inst.DeploymentMode != domain.ModeK8s {
		return nil, ErrNoDatabaseNeedsKubernetes
	}
	// A new add would overwrite the engine and the record the sweep removes the
	// old cluster by.
	if failedAddStillStands(inst) {
		return nil, fmt.Errorf("%w: the database of an earlier failed add is still being removed (%s)", ErrProjectOperationRunning, inst.ProjectID)
	}
	// The earlier add may have left logins it could not remove, a sealed vault for
	// one. With no failure on record, filed credentials are not ours to clear (EXC-415).
	if inst.FailureReason != "" {
		if err := s.deleteDatabaseCredentials(inst.ProjectID); err != nil {
			log.Printf("ERROR: clear the failed add's logins of %s: %v", inst.ProjectID, err)
			return nil, fmt.Errorf("%w: the logins of an earlier failed add cannot be removed yet (%s)", ErrProjectOperationRunning, inst.ProjectID)
		}
	}
	begun := time.Now()
	if err := s.refuseAddBackupLimits(req, inst.Tier); err != nil {
		return nil, err
	}
	tier, err := s.databaseTier(ctx, &req, inst.Tier)
	if err != nil {
		if errors.Is(err, config.ErrTenantParameter) || errors.Is(err, ErrBackupStoreChosenByPlatform) {
			return nil, fmt.Errorf("%w: %w", ErrDatabaseRequestInvalid, err)
		}
		return nil, err
	}
	req.OrgID = inst.OrgID // before the backups are settled: MySQL's credential is minted for the org's prefix
	prov, major, err := s.admitDatabase(ctx, &req, inst.Tier, tier, inst.ProjectID)
	if err != nil {
		return nil, err
	}
	applyDatabaseChoices(inst, req, tier, major)
	inst.Status = string(domain.StatusProvisioning)
	inst.CurrentStage = domain.StageValidating
	inst.CurrentStep = ""
	inst.FailureReason, inst.FailureStage, inst.FailureStep, inst.RollbackLog = "", "", "", ""
	if err := s.store.(storage.ProjectDatabaseStore).StartDatabaseAdd(inst, start.from, start.maxProjects); err != nil {
		return nil, err
	}

	req.ProjectName = inst.ProjectID
	req.IntoExistingNamespace = true
	return &admittedProject{svc: s, start: begun, inst: inst, req: req, prov: prov, tier: tier,
		fail: s.handleAddDatabaseFailure, opts: RegistrationOptions{AddingDatabase: true}}, nil
}

// handleAddDatabaseFailure rolls back what the add built and returns the
// project to ACTIVE without a database, the failure kept on the row.
func (s *ProvisioningService) handleAddDatabaseFailure(ctx context.Context, inst *domain.DatabaseInstance,
	req domain.ProvisioningRequest, err error, pc *provisioner.ProvisionContext) *domain.ProvisioningResponse {
	s.recordProvisionFailure(ctx, inst, req, err, pc)
	// A cluster that is still there is still archiving: purging now would leave
	// new files behind that block every retry. The sweep purges once it has gone.
	if failedCleanupOf(inst, removeDatabaseCleanup(inst.Namespace)) {
		if inst.BackupEnabled != nil && *inst.BackupEnabled {
			inst.FailureReason += purgeWaitingNote
		}
	} else {
		s.purgeFailedAddBackups(ctx, inst)
	}
	inst.Status = string(domain.StatusActive)
	inst.CurrentStage = domain.StageCompleted
	inst.CurrentStep = ""
	inst.NoDatabase = true
	inst.Host, inst.ReadOnlyHost, inst.DatabaseName, inst.Username, inst.Password, inst.SSLMode = "", "", "", "", "", ""
	inst.Port = nil
	inst.MetricsEndpoint = ""
	// No database, so nothing is backed up: the backup credential renewal
	// reads this flag and must not look for a secret the rollback removed.
	inst.BackupEnabled, inst.BackupSchedule, inst.BackupRetentionDays = nil, "", nil
	resp := s.saveProvisionFailure(inst)
	resp.FailureReason = domain.ForAddedDatabase(resp.FailureReason)
	return resp
}

// purgeFailedAddBackups clears what the failed database archived. The cluster
// starts archiving as soon as its primary is up, and a later add is admitted
// only onto an empty backup prefix; the project id is fixed, so without this
// one failure after the pods came up would block every retry.
func (s *ProvisioningService) purgeFailedAddBackups(ctx context.Context, inst *domain.DatabaseInstance) {
	if inst.BackupEnabled == nil || !*inst.BackupEnabled {
		return
	}
	if s.backupPurger == nil {
		inst.FailureReason += purgeNoPurgerNote
		return
	}
	if err := s.purgeAddedDatabaseBackups(ctx, inst); err != nil {
		inst.FailureReason += purgeFailedNote
	}
}

func (s *ProvisioningService) purgeAddedDatabaseBackups(ctx context.Context, inst *domain.DatabaseInstance) error {
	cleanupCtx, cancel := provisioner.CleanupContext(ctx)
	defer cancel()
	if _, err := s.backupPurger.Purge(cleanupCtx, inst); err != nil && !errors.Is(err, ErrNoBackupsForMode) {
		log.Printf("ERROR: purge backups of the failed database add of %s: %v", inst.ProjectID, err)
		return err
	}
	return nil
}

// RecoverInterruptedDatabaseAdds finishes what a process that died mid-add
// left: a project without a database still marked PROVISIONING, whose lease
// nobody holds. Its database resources are removed, its backup prefix and
// database credentials cleared, and it returns to ACTIVE without a database
// with the interruption recorded, so the add can be retried. An add alive on
// another replica holds its lease and is left alone.
func (s *ProvisioningService) RecoverInterruptedDatabaseAdds(ctx context.Context) []string {
	if s.older.mayRemove(ctx) != nil {
		return nil
	}
	all, err := s.store.FindAll()
	if err != nil {
		log.Printf("ERROR: list projects to recover interrupted database adds: %v", err)
		return nil
	}
	var recovered []string
	for _, inst := range all {
		if !inst.NoDatabase || inst.Status != string(domain.StatusProvisioning) {
			continue
		}
		if err := s.recoverInterruptedAdd(ctx, inst.ProjectID); err != nil {
			if !errors.Is(err, ErrProjectOperationRunning) {
				log.Printf("ERROR: recover interrupted database add of %s: %v", inst.ProjectID, err)
			}
			continue
		}
		recovered = append(recovered, inst.ProjectID)
	}
	return recovered
}

func (s *ProvisioningService) recoverInterruptedAdd(ctx context.Context, projectID string) error {
	inst, release, err := s.holdProject(ctx, projectID, OperationAddDatabase, requireBuilding)
	if err != nil {
		return err
	}
	defer release()
	if !inst.NoDatabase {
		return nil
	}
	if inst.DeploymentMode == domain.ModeK8s {
		remover, err := s.databaseRemover(inst.DBType)
		if err != nil {
			return err
		}
		cleanupCtx, cancel := provisioner.CleanupContext(ctx)
		defer cancel()
		if err := remover.RemoveDatabase(cleanupCtx, inst.Namespace, inst.ProjectID); err != nil {
			return err
		}
	}
	if err := s.deleteDatabaseCredentials(inst.ProjectID); err != nil {
		return err
	}
	inst.FailureReason = AddInterruptedReason
	inst.FailureStage, inst.FailureStep = inst.CurrentStage, inst.CurrentStep
	s.purgeFailedAddBackups(ctx, inst)
	inst.Status = string(domain.StatusActive)
	inst.CurrentStage = domain.StageCompleted
	inst.CurrentStep = ""
	inst.Host, inst.ReadOnlyHost, inst.DatabaseName, inst.Username, inst.SSLMode = "", "", "", "", ""
	inst.Port = nil
	inst.BackupEnabled, inst.BackupSchedule, inst.BackupRetentionDays = nil, "", nil
	if err := s.store.UpdateIfStatus(inst, string(domain.StatusProvisioning)); err != nil {
		return err
	}
	countFailedOperation(metrics.OperationAddDatabase, projectID, nil)
	return nil
}

// databaseRemover tears down a database added into a project's namespace,
// by the provisioner of the engine the add recorded.
type databaseRemover interface {
	RemoveDatabase(ctx context.Context, namespace, projectID string) error
}

func (s *ProvisioningService) databaseRemover(dbType domain.DatabaseType) (databaseRemover, error) {
	if dbType == domain.MySQL {
		return s.mysqlServerOf()
	}
	return s.postgresProvisioner()
}

// requireBuilding admits only a project whose build is recorded in flight.
func requireBuilding(projectID, status string) error {
	if status != string(domain.StatusProvisioning) {
		return fmt.Errorf("project %s is %s: %w", projectID, status, storage.ErrProjectStatusChanged)
	}
	return nil
}

// databaseLoginRoles are the logins filed for a database. They are named because
// the credential prefix also holds secrets that aren't the database's (jwt_keys).
var databaseLoginRoles = []string{roleAdmin, roleAuthAdmin, roleApp, roleWatcher, roleScheduler, roleReader, roleRuntime, docBrowserCredential, domain.DocumentRecordCredential}

// deleteDatabaseCredentials removes the database logins filed for a project,
// and nothing else it keeps in the vault.
func (s *ProvisioningService) deleteDatabaseCredentials(projectID string) error {
	if s.vault == nil {
		return nil
	}
	for _, role := range databaseLoginRoles {
		if err := s.vault.Delete(vaultCredentialPath(projectID, role)); err != nil && !errors.Is(err, vault.ErrNotFound) {
			return fmt.Errorf("delete %s credential: %w", role, err)
		}
	}
	return nil
}

// AddInterruptedReason is the stored reason of an add-database the platform
// restarted under; it names nothing of the cluster, so a customer reads it.
const AddInterruptedReason = "the database add was interrupted; its resources were removed"

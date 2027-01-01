package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-946: a project container holds databases. One added to a container is a database row of its own,
// built in a namespace of its own that is fenced to the container's apps, and it fails, is retried and is
// deleted as every database with its own namespace is. Only its admission differs: it takes no project
// slot.

// SetContainerStore gives the service the project containers. Without it nothing is added to a container.
func (s *ProvisioningService) SetContainerStore(containers storage.ProjectWriteStore) {
	s.containers = containers
}

// AddContainerDatabase adds a database to the container, recorded under ownerID, and answers once it is
// built or has failed. A failed add leaves the container without the database and with the reason on it
// (EXC-943), so the add is simply made again. A container that still holds the database-less stub it was
// created as gets its database in the stub, as POST .../database on the stub does.
func (s *ProvisioningService) AddContainerDatabase(ctx context.Context, containerID, ownerID string, req domain.ProvisioningRequest) (*domain.ProvisioningResponse, error) {
	// The caller waits for the answer but does not own the build or its lease.
	ctx = context.WithoutCancel(ctx)
	add, err := s.admitContainerDatabase(ctx, containerID, ownerID, req)
	if err != nil {
		return nil, err
	}
	resp, err := add.run(ctx)
	if err != nil {
		err = startedAdd{err}
	}
	return resp, err
}

// ErrAddStarted marks the failure of an add that had already started to build (EXC-1131).
var ErrAddStarted = errors.New("the database add had started")

type startedAdd struct{ error }

func (e startedAdd) Unwrap() error        { return e.error }
func (e startedAdd) Is(target error) bool { return target == ErrAddStarted }

// ContainerIsEmpty says the container holds no database; an answer that cannot be read is no.
func (s *ProvisioningService) ContainerIsEmpty(ctx context.Context, containerID string) bool {
	if s.containers == nil {
		return false
	}
	held, err := s.containers.DatabasesInProject(ctx, containerID)
	if err != nil {
		log.Printf("WARNING: count the databases of %s: %v", containerID, err)
		return false
	}
	return held == 0
}

// AddContainerDatabaseInBackground admits the add as AddContainerDatabase does and answers as soon as the
// database is recorded PROVISIONING; the build runs on, holding its lease, and its outcome is on the
// container: its database, or none and the reason.
func (s *ProvisioningService) AddContainerDatabaseInBackground(ctx context.Context, containerID, ownerID string, req domain.ProvisioningRequest) (*domain.ProvisioningResponse, error) {
	ctx = context.WithoutCancel(ctx)
	add, err := s.admitContainerDatabase(ctx, containerID, ownerID, req)
	if err != nil {
		return nil, err
	}
	accepted := projectResponse(add.admitted.inst)
	s.startInBackground(func() {
		if _, err := add.run(ctx); err != nil {
			log.Printf("database add of %s to %s did not finish: %v", accepted.ProjectID, containerID, err)
		}
	})
	return accepted, nil
}

// containerAdd is an admitted add: the build, the lease it holds, and, for a database that got a row of
// its own, the container a failed attempt is cleared out of. A filled stub settles as the stub path does.
type containerAdd struct {
	svc       *ProvisioningService
	admitted  *admittedProject
	release   func()
	clearFrom string
}

// run builds under the lease. A build that failed is rolled back and recorded FAILED as every failed
// build is; then, the lease released, the attempt is cleared away.
func (a containerAdd) run(ctx context.Context) (*domain.ProvisioningResponse, error) {
	resp, err := func() (*domain.ProvisioningResponse, error) {
		defer a.release()
		return a.admitted.build(ctx)
	}()
	if err == nil && resp != nil && a.clearFrom != "" && resp.Status == string(domain.StageFailed) {
		a.svc.settleFailedContainerAdd(ctx, a.admitted.inst.ProjectID, a.clearFrom)
	}
	return resp, err
}

// runHeld is run for the database of a held restore. The build files it as loading (LoadingHeldBackup) under its own
// lease, and the lease is handed to the caller instead of released, so there is no moment a database is filed as
// loading while its lease is free for a recovery pass to take (EXC-944). release is a no-op when nothing is left to hold.
func (a containerAdd) runHeld(ctx context.Context) (*domain.ProvisioningResponse, func(), error) {
	resp, err := a.admitted.build(ctx)
	if err == nil && resp != nil && resp.Status == string(domain.StatusRestoring) {
		return resp, a.release, nil
	}
	a.release()
	if err == nil && resp != nil && a.clearFrom != "" && resp.Status == string(domain.StageFailed) {
		a.svc.settleFailedContainerAdd(ctx, a.admitted.inst.ProjectID, a.clearFrom)
	}
	return resp, func() {}, err
}

func (s *ProvisioningService) admitContainerDatabase(ctx context.Context, containerID, ownerID string, req domain.ProvisioningRequest) (containerAdd, error) {
	return s.admitContainerDatabaseFor(ctx, containerID, ownerID, req, false)
}

// admitContainerDatabaseFor is the admission of every add. refuseStub is a restore's: it never fills the database-less
// stub, because the stub's row is the project's own and a failed load must never have it to remove (EXC-944).
func (s *ProvisioningService) admitContainerDatabaseFor(ctx context.Context, containerID, ownerID string, req domain.ProvisioningRequest, refuseStub bool) (containerAdd, error) {
	if s.containers == nil {
		return containerAdd{}, errStoreCannotAddDatabase
	}
	if err := s.checkContainerAddRequest(req); err != nil {
		return containerAdd{}, err
	}
	container, err := s.openContainer(ctx, containerID)
	if err != nil {
		return containerAdd{}, err
	}
	if err := s.orgGuard.CheckOrg(ctx, container.OrgID); err != nil {
		return containerAdd{}, err
	}
	stub, held, err := s.databasesOf(ctx, container.ID)
	if err != nil {
		return containerAdd{}, err
	}
	if err := refuseBesideDatabase(ctx, container.ID, held); err != nil {
		return containerAdd{}, err
	}
	if stub != "" {
		if refuseStub {
			return containerAdd{}, ErrHeldRestoreIntoStub
		}
		if req.ProjectName != "" {
			return containerAdd{}, errFirstDatabaseNamed{}
		}
		admitted, release, err := s.admitDatabaseAdd(ctx, stub, req)
		return containerAdd{svc: s, admitted: admitted, release: release}, err
	}
	if err := s.checkDatabaseName(ctx, container.ID, req.ProjectName, held); err != nil {
		return containerAdd{}, err
	}
	if err := s.labelContainerNamespace(ctx, container); err != nil {
		return containerAdd{}, err
	}
	start := time.Now()
	admitted, release, err := s.admitNewContainerDatabase(ctx, container, ownerID, req, start)
	if err != nil {
		metrics.ObserveProvision(start, err)
	}
	return containerAdd{svc: s, admitted: admitted, release: release, clearFrom: container.ID}, err
}

// labelContainerNamespace labels the container's own namespace, where a legacy project's apps run, with
// the container before a database is built in a namespace of its own, so that database admits those apps.
// A container with no namespace of its own runs no apps there and has nothing to label.
func (s *ProvisioningService) labelContainerNamespace(ctx context.Context, container *domain.Project) error {
	if s.deploymentMode() != domain.ModeK8s || s.k8sClient == nil || container.Namespace == "" {
		return nil
	}
	err := s.k8sClient.LabelContainerNamespace(ctx, container.Namespace, container.OrgID, container.ID)
	if errors.Is(err, k8s.ErrNamespaceMissing) {
		return nil
	}
	return err
}

// checkAddRequest refuses an add that names more than database settings, or settings no database can have.
func (s *ProvisioningService) checkAddRequest(req domain.ProvisioningRequest) error {
	if req.NoDatabase || req.ProjectName != "" || req.OrgID != "" {
		return ErrAddDatabaseRequest
	}
	if err := validateDatabaseRequest(req); err != nil {
		return fmt.Errorf(wrappedPair, ErrDatabaseRequestInvalid, s.hostedRefusal(err))
	}
	return s.requireDocumentDBInstalled(req)
}

// checkContainerAddRequest is checkAddRequest for an add to a project container, which may name the database.
func (s *ProvisioningService) checkContainerAddRequest(req domain.ProvisioningRequest) error {
	if err := validateDatabaseName(req.ProjectName); err != nil {
		return err
	}
	if domain.ReservedDatabaseName(req.DatabaseName) {
		return fmt.Errorf("%w: databaseName %q is reserved", ErrDatabaseRequestInvalid, req.DatabaseName)
	}
	req.ProjectName = ""
	return s.checkAddRequest(req)
}

// openContainer reads a container that may take a database. An id that is not a container's, an unknown
// one and a container that is closing all answer the same not-found.
func (s *ProvisioningService) openContainer(ctx context.Context, containerID string) (*domain.Project, error) {
	if !domain.IsContainerID(containerID) {
		return nil, fmt.Errorf(namedFormat, ErrProjectNotFound, containerID)
	}
	container, err := s.containers.FindProject(ctx, containerID)
	if errors.Is(err, storage.ErrContainerNotFound) || (err == nil && (container == nil || container.Status != domain.ProjectActive)) {
		return nil, fmt.Errorf(namedFormat, ErrProjectNotFound, containerID)
	}
	if err != nil {
		return nil, withDetail(ErrProjectStoreUnavailable, "read container %s: %v", containerID, err)
	}
	return container, nil
}

// databasesOf is what the container holds: the id of the database-less stub an add fills (or ""), and how
// many databases besides it. A read replica and a database being removed are not counted, as in the store.
func (s *ProvisioningService) databasesOf(ctx context.Context, containerID string) (string, int, error) {
	services, err := s.containers.ServicesOfProject(ctx, containerID)
	if err != nil {
		return "", 0, withDetail(ErrProjectStoreUnavailable, "list the services of %s: %v", containerID, err)
	}
	stub, held := "", 0
	for _, service := range services {
		if service.Kind != domain.ServiceDatabase {
			continue
		}
		row, err := s.store.FindByProjectID(service.ID)
		if err != nil {
			return "", 0, withDetail(ErrProjectStoreUnavailable, "read database %s: %v", service.ID, err)
		}
		switch {
		case row == nil || row.IsReadReplica() || domain.IsDeletionStatus(row.Status):
		case stub == "" && row.NoDatabase && row.Status == string(domain.StatusActive):
			stub = row.ProjectID
		default:
			held++
		}
	}
	return stub, held, nil
}

// admitNewContainerDatabase writes the database's row under the org lock, which is what admits it to the
// container and the plan budget, before any cluster resource exists. The lease is taken before the row
// commits, so nothing else can act on a database that is still being built.
func (s *ProvisioningService) admitNewContainerDatabase(ctx context.Context, container *domain.Project, ownerID string, req domain.ProvisioningRequest, start time.Time) (*admittedProject, func(), error) {
	req.OrgID, req.OwnerID = container.OrgID, ownerID
	inst, prov, tier, err := s.prepareContainerDatabase(ctx, container, &req)
	if err != nil {
		return nil, nil, err
	}
	release, claimed, err := s.claimer().Claim(ctx, inst.ProjectID, OperationAddDatabase)
	if err != nil {
		return nil, nil, fmt.Errorf("claim database for %s: %w", OperationAddDatabase, err)
	}
	if !claimed {
		return nil, nil, fmt.Errorf(banBusyFormat, ErrProjectOperationRunning, inst.ProjectID)
	}
	if err := s.insertContainerDatabase(ctx, inst, container.ID); err != nil {
		release()
		return nil, nil, err
	}
	// The insert settled the name, under the lock that keeps the project's names apart.
	req.ProjectName, req.DatabaseName = inst.ProjectID, inst.DatabaseName
	if inst.DeploymentMode == domain.ModeK8s {
		req.ContainerID = container.ID
	}
	admitted := &admittedProject{svc: s, start: start, inst: inst, req: req, prov: prov, tier: tier,
		fail: s.handleContainerAddFailure, countAs: metrics.OperationAddDatabase}
	return admitted, admitted.holdUntilRegistered(release), nil
}

func (s *ProvisioningService) prepareContainerDatabase(ctx context.Context, container *domain.Project, req *domain.ProvisioningRequest) (*domain.DatabaseInstance, provisioner.DatabaseProvisioner, config.TierConfig, error) {
	tierType, err := s.orgTier(ctx, container.OrgID)
	if err != nil {
		return nil, nil, config.TierConfig{}, err
	}
	if err := s.refuseAddBackupLimits(*req, tierType); err != nil {
		return nil, nil, config.TierConfig{}, err
	}
	tier, err := s.databaseTier(ctx, req, tierType)
	if err != nil {
		if errors.Is(err, config.ErrTenantParameter) || errors.Is(err, ErrBackupStoreChosenByPlatform) {
			err = fmt.Errorf(wrappedPair, ErrDatabaseRequestInvalid, err)
		}
		return nil, nil, config.TierConfig{}, err
	}
	databaseID, err := s.generateUniqueProjectRef()
	if err != nil {
		return nil, nil, config.TierConfig{}, err
	}
	prov, major, err := s.admitDatabase(ctx, req, tierType, tier, databaseID)
	if err != nil {
		return nil, nil, config.TierConfig{}, err
	}
	name := container.Name
	if req.ProjectName != "" {
		name = req.ProjectName
	}
	inst := newDatabaseRow(databaseID, name, container.OrgID, req.OwnerID, tierType, s.deploymentMode())
	applyDatabaseChoices(inst, *req, tier, major)
	inst.DatabaseName = req.DatabaseName
	return inst, prov, tier, nil
}

// newDatabaseRow is the row of a database about to be built, in the namespace named after it.
func newDatabaseRow(id, name, orgID, ownerID string, tier domain.TierType, mode domain.DeploymentMode) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{
		ProjectID:      id,
		Infra:          domain.NewInfraNames(id),
		ProjectName:    name,
		OrgID:          orgID,
		OwnerID:        ownerID,
		Tier:           tier,
		DeploymentMode: mode,
		Namespace:      fmt.Sprintf(namespaceFormat, orgID, id),
		Status:         string(domain.StatusProvisioning),
		CurrentStage:   domain.StageValidating,
		CreatedAt:      &domain.FlexTime{Time: time.Now()},
	}
}

type firstOnlyKey struct{}

// WithFirstDatabaseOnly marks an add that may only be its project's first database: the store decides that under
// its lock, and a project that already holds one refuses with storage.ErrProjectHasDatabase.
func WithFirstDatabaseOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, firstOnlyKey{}, true)
}

func firstDatabaseOnly(ctx context.Context) bool {
	only, _ := ctx.Value(firstOnlyKey{}).(bool)
	return only
}

// refuseBesideDatabase is the one check of an add that may only be its project's first database, whichever route it
// came by: a project that already holds a database refuses it.
func refuseBesideDatabase(ctx context.Context, containerID string, held int) error {
	if held > 0 && firstDatabaseOnly(ctx) {
		return fmt.Errorf("container %s: %w", containerID, storage.ErrProjectHasDatabase)
	}
	return nil
}

// refuseBesideDatabaseOf is refuseBesideDatabase for an add named by its database row: the row's project is counted.
func (s *ProvisioningService) refuseBesideDatabaseOf(ctx context.Context, databaseID string) error {
	if !firstDatabaseOnly(ctx) || s.containers == nil {
		return nil
	}
	container, err := s.containers.ProjectForDatabase(ctx, databaseID)
	if err != nil {
		return withDetail(ErrProjectStoreUnavailable, "read the project of %s: %v", databaseID, err)
	}
	if container == nil {
		return nil
	}
	_, held, err := s.databasesOf(ctx, container.ID)
	if err != nil {
		return err
	}
	return refuseBesideDatabase(ctx, container.ID, held)
}

// errStubAppeared is an add that found a stub in the container only inside the transaction: a stub is
// filled through its own lease, so nothing is written and the caller tries again.
var errStubAppeared = fmt.Errorf("%w: the project's first database is being set up", ErrProjectOperationRunning)

func (s *ProvisioningService) insertContainerDatabase(ctx context.Context, inst *domain.DatabaseInstance, containerID string) error {
	more := !firstDatabaseOnly(ctx)
	err := s.containers.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		id, err := w.InsertContainerDatabase(ctx, inst, containerID, more)
		if err != nil {
			return err
		}
		if id != inst.ProjectID {
			return errStubAppeared
		}
		// The failure of an earlier add is answered by this one.
		return w.RecordAddFailure(ctx, containerID, "")
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, storage.ErrContainerNotFound):
		return fmt.Errorf(namedFormat, ErrProjectNotFound, containerID)
	case errors.Is(err, storage.ErrProjectHasDatabase), errors.Is(err, storage.ErrProjectExists),
		errors.Is(err, storage.ErrProjectDeleting), errors.Is(err, ErrDatabaseNameTaken),
		errors.Is(err, ErrProjectOperationRunning), isPlanBudgetRefusal(err):
		return err
	default:
		return withDetail(ErrProjectStoreUnavailable, "add database to %s: %v", containerID, err)
	}
}

// errContainersNotWired is a store that holds containers which the service was never given: whether a
// namespace is a database's own cannot be read, and it is not guessed.
var errContainersNotWired = errors.New("the project containers were not given to provisioning")

// createNamespace makes the namespace a database's row names, again: a database namespace fenced to
// containerID, or a project namespace when containerID is empty (see databaseNamespaceContainer).
func (s *ProvisioningService) createNamespace(ctx context.Context, inst *domain.DatabaseInstance, containerID string) error {
	if containerID != "" {
		return s.k8sClient.CreateDatabaseNamespace(ctx, inst.Namespace, inst.OrgID, containerID)
	}
	return s.k8sClient.CreateProjectNamespace(ctx, inst.Namespace, inst.OrgID)
}

// databaseNamespaceContainer is the container a database namespace is fenced to, or "" for a row that
// lives in its project's namespace (its container's own namespace, where the project's apps run). It is
// read and never guessed: a container that cannot be read is an error. Only a store that holds no
// containers at all (the file store) has none to read.
func (s *ProvisioningService) databaseNamespaceContainer(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	if s.containers == nil {
		if _, holds := s.store.(storage.ProjectReader); holds {
			return "", errContainersNotWired
		}
		return "", nil
	}
	container, err := s.containers.ProjectForDatabase(ctx, inst.ProjectID)
	if err != nil {
		return "", fmt.Errorf(readContainerFormat, inst.ProjectID, err)
	}
	if container.Namespace == inst.Namespace {
		return "", nil
	}
	return container.ID, nil
}

// maxDatabaseNameLength is the longest name a database of a project may have.
const maxDatabaseNameLength = 63

var databaseNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.-]*$`)

// errFirstDatabaseNamed refuses a name for the database that fills a project's placeholder, saying what to
// do instead. It is an ErrAddDatabaseRequest.
type errFirstDatabaseNamed struct{}

func (errFirstDatabaseNamed) Error() string {
	return "the project's first database takes the project's name: add it again without a name"
}

func (errFirstDatabaseNamed) Is(target error) bool { return target == ErrAddDatabaseRequest }

// ErrDatabaseNameRequired refuses a database added beside another without a name to tell them apart.
var ErrDatabaseNameRequired = errors.New("a database added beside another needs a name of its own")

// ErrDatabaseNameTaken refuses a name another database of the project already has, one being deleted included.
var ErrDatabaseNameTaken = storage.ErrDatabaseNameTaken

// validateDatabaseName accepts no name, or a plain one: letters, digits, spaces, dots, dashes and underscores.
func validateDatabaseName(name string) error {
	if name == "" {
		return nil
	}
	if len(name) > maxDatabaseNameLength || strings.TrimSpace(name) != name || !databaseNamePattern.MatchString(name) {
		return fmt.Errorf("%w: a database name is up to %d letters, digits, spaces, dots, dashes or underscores", ErrDatabaseRequestInvalid, maxDatabaseNameLength)
	}
	return nil
}

// checkDatabaseName is the early answer on a database's name; the store decides again under the org lock.
// held is how many databases the project already has: from the second on, the name is required.
func (s *ProvisioningService) checkDatabaseName(ctx context.Context, containerID, name string, held int) error {
	if held > 0 && name == "" {
		return ErrDatabaseNameRequired
	}
	if name == "" {
		return nil
	}
	services, err := s.containers.ServicesOfProject(ctx, containerID)
	if err != nil {
		return withDetail(ErrProjectStoreUnavailable, "list the services of %s: %v", containerID, err)
	}
	for _, service := range services {
		if service.Kind != domain.ServiceDatabase {
			continue
		}
		row, err := s.store.FindByProjectID(service.ID)
		if err != nil {
			return withDetail(ErrProjectStoreUnavailable, "read database %s: %v", service.ID, err)
		}
		if row != nil && strings.EqualFold(row.ProjectName, name) {
			return fmt.Errorf(namedFormat, ErrDatabaseNameTaken, name)
		}
	}
	return nil
}

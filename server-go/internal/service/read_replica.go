package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	namedFormat     = "%w: %s"
	namespaceFormat = "%s-%s"
	parenFormat     = "%w (%s)"
	replicaFailed   = "FAILED"
	// maxReplicaDefaultName is as long as a name may be, so a default made of a long source name still fits.
	maxReplicaDefaultName = domain.MaxProjectNameLength
)

var (
	// ErrReplicaBuilderUnavailable is a create of a replica on a platform that cannot build one: no row is made.
	ErrReplicaBuilderUnavailable = errors.New("read replicas cannot be built on this platform yet")
	// ErrReplicaLimitReached is a source already holding as many replicas as its plan allows.
	ErrReplicaLimitReached = storage.ErrReplicaLimitReached
	// ErrSourceHasReplicas refuses deleting a database that read replicas still stream from.
	ErrSourceHasReplicas = storage.ErrSourceHasReplicas
	// ErrReplicaStoreUnsupported is a project store that cannot count replicas or admit one atomically; a
	// replica is refused on it rather than admitted unchecked.
	ErrReplicaStoreUnsupported = errors.New("this project store does not hold read replicas")
	// ErrInvalidReplicaName is a replica name that is blank or longer than a project name may be.
	ErrInvalidReplicaName = fmt.Errorf("a replica's name must be 1 to %d characters", domain.MaxProjectNameLength)
)

// ReplicaBuilder builds the cluster of an admitted replica and brings it to ACTIVE, or returns why it could not.
// The replica's row exists and is PROVISIONING when it is called. The Kubernetes builder is kubeReplicaBuilder;
// a single host has none (EXC-956).
type ReplicaBuilder interface {
	BuildReplica(ctx context.Context, replica, source *domain.DatabaseInstance) error
}

// ReplicaRequest is what a caller chooses about a replica: its display name, and who owns it. The org, the
// engine, the plan and the disk are the source's, never the caller's.
type ReplicaRequest struct {
	Name    string
	OwnerID string
}

// SetReplicaBuilder wires what builds a replica; without one a create is refused before it writes anything.
func (s *ProvisioningService) SetReplicaBuilder(builder ReplicaBuilder) { s.replicaBuilder = builder }

// CreateReadReplica admits a read replica of a running Postgres primary of the org that owns it, and hands it
// to the builder in the background. It returns the row as admitted, PROVISIONING; a build that fails leaves the
// row FAILED with the reason. A replica holds no project slot but counts against the plan's replicas per source.
func (s *ProvisioningService) CreateReadReplica(ctx context.Context, sourceID string, req ReplicaRequest) (*domain.DatabaseInstance, error) {
	if s.replicaBuilder == nil {
		return nil, ErrReplicaBuilderUnavailable
	}
	source, err := s.store.FindByProjectID(sourceID)
	if err != nil || source == nil {
		return nil, fmt.Errorf(namedFormat, ErrProjectNotFound, sourceID)
	}
	if err := s.orgGuard.CheckOrg(ctx, source.OrgID); err != nil {
		return nil, err
	}
	// The replica is owned by whoever asked for it, which can be another member than the source's creator.
	if err := s.orgGuard.CheckCreator(ctx, req.OwnerID); err != nil {
		return nil, err
	}
	if err := domain.ValidateReplicaSource(source); err != nil {
		return nil, err
	}
	if checker, ok := s.replicaBuilder.(replicaSourceChecker); ok {
		if err := checker.CheckReplicaSource(ctx, source); err != nil {
			return nil, err
		}
	}
	name, err := replicaName(source, req.Name)
	if err != nil {
		return nil, err
	}
	plan, err := s.replicaPlan(ctx, source)
	if err != nil {
		return nil, err
	}
	maxReplicas := plan.MaxReplicas
	// The replica gets the source's disk, so it is held to the platform's storage room as a new database is:
	// refused here, not accepted as PROVISIONING and failed seconds later (EXC-1059).
	if err := s.requireReplicaRoom(ctx, source, plan); err != nil {
		return nil, err
	}
	// The lease is taken before the row exists, so a row anyone can see is one whose builder holds it.
	ref, err := s.generateUniqueProjectRef()
	if err != nil {
		return nil, err
	}
	release, err := s.holdReplicaBuild(ctx, ref)
	if err != nil {
		return nil, err
	}
	replica, err := s.admitReplicaRow(source, name, req.OwnerID, ref, maxReplicas)
	if err != nil {
		release()
		return nil, err
	}
	builder := s.replicaBuilder
	buildCtx := context.WithoutCancel(ctx)
	s.startInBackground(func() {
		defer release()
		s.buildReplica(buildCtx, builder, replica, source)
	})
	return replica, nil
}

// replicaName is the name a replica is made with: the caller's, or one derived from the source, trimmed.
func replicaName(source *domain.DatabaseInstance, requested string) (string, error) {
	if requested == "" {
		derived := []rune(source.ProjectName + " replica")
		requested = string(derived[:min(len(derived), maxReplicaDefaultName)])
	}
	name, ok := domain.NormalizeProjectName(requested)
	if !ok {
		return "", ErrInvalidReplicaName
	}
	return name, nil
}

// replicaPlan is the plan of the source's org: how many replicas it allows, and what a copy is sized from.
func (s *ProvisioningService) replicaPlan(ctx context.Context, source *domain.DatabaseInstance) (config.TierConfig, error) {
	tier, err := s.orgTier(ctx, source.OrgID)
	if err != nil {
		return config.TierConfig{}, err
	}
	return s.tierConfig(ctx, tier)
}

// requireReplicaRoom asks for the room one more copy of the source's disk needs: the platform's storage
// budget, then a server with room for the volume.
func (s *ProvisioningService) requireReplicaRoom(ctx context.Context, source *domain.DatabaseInstance, plan config.TierConfig) error {
	plan.Instances = 1
	if source.StorageSize != "" {
		plan.StorageSize = source.StorageSize
	}
	return s.requireStorageRoom(ctx, source.StorageClass, source.DBType, plan)
}

// replicasOf lists the replicas of a project. A store that cannot say is an error: a delete guard that reads
// "none" from a store that never looked would let a source go with its replicas still streaming.
func (s *ProvisioningService) replicasOf(sourceID string) ([]*domain.DatabaseInstance, error) {
	reader, ok := s.store.(storage.ReplicaReader)
	if !ok {
		return nil, ErrReplicaStoreUnsupported
	}
	replicas, err := reader.FindReplicasOf(sourceID)
	if err != nil {
		return nil, withDetail(ErrProjectStoreUnavailable, "list replicas: %v", err)
	}
	return replicas, nil
}

func (s *ProvisioningService) admitReplicaRow(source *domain.DatabaseInstance, name, ownerID, ref string, maxReplicas int) (*domain.DatabaseInstance, error) {
	admitter, ok := s.store.(storage.ReplicaAdmitter)
	if !ok {
		return nil, ErrReplicaStoreUnsupported
	}
	copies := 1
	replica := &domain.DatabaseInstance{
		ProjectID:       ref,
		Infra:           domain.NewInfraNames(ref),
		ProjectName:     name,
		OrgID:           source.OrgID,
		OwnerID:         ownerID,
		Tier:            source.Tier,
		DeploymentMode:  source.DeploymentMode,
		Namespace:       fmt.Sprintf(namespaceFormat, source.OrgID, ref),
		Status:          domain.StatusProvisioning,
		CurrentStage:    domain.StageValidating,
		CreatedAt:       &domain.FlexTime{Time: time.Now()},
		DBType:          source.DBType,
		PostgresVersion: source.PostgresVersion,
		DocumentDB:      source.DocumentDB,
		StorageClass:    source.StorageClass,
		StorageSize:     source.StorageSize,
		Parameters:      maps.Clone(source.Parameters),
		Copies:          &copies,
		Kind:            domain.KindReadReplica,
		SourceProjectID: source.ProjectID,
	}
	if err := domain.ValidateReplicaKind(replica); err != nil {
		return nil, err
	}
	// No slot is taken. The plan's limit is counted where the row is written, so two creates cannot both pass it.
	switch err := admitter.CreateReplicaWithinLimit(replica, maxReplicas); {
	case err == nil:
		return replica, nil
	case errors.Is(err, storage.ErrReplicaSourceInvalid):
		return nil, fmt.Errorf("%w: the database is no longer a running primary", domain.ErrReplicaSourceUnsuitable)
	case errors.Is(err, storage.ErrReplicaLimitReached):
		return nil, &ReplicaLimitError{Limit: maxReplicas, Holders: s.replicaHolders(source.ProjectID)}
	case isCreationRefusal(err):
		return nil, err
	default:
		return nil, withDetail(ErrProjectStoreUnavailable, "create replica: %v", err)
	}
}

// isCreationRefusal is a refusal the caller can act on, with its numbers, and not a fault of the store.
func isCreationRefusal(err error) bool {
	var refusal *planbudget.Refusal
	return errors.As(err, &refusal)
}

// buildReplica runs the builder and records a failure on the row.
func (s *ProvisioningService) buildReplica(ctx context.Context, builder ReplicaBuilder, replica, source *domain.DatabaseInstance) {
	err := builder.BuildReplica(ctx, replica, source)
	if err == nil {
		return
	}
	log.Printf("read replica %s of %s did not build: %v", replica.ProjectID, source.ProjectID, err)
	stored, findErr := s.store.FindByProjectID(replica.ProjectID)
	if findErr != nil || stored == nil {
		return
	}
	// Only while the row is still being built: a delete that landed meanwhile is never turned into a failure.
	expected := string(domain.StatusProvisioning)
	stored.Status, stored.FailureReason = replicaFailed, err.Error()
	if updateErr := s.store.UpdateIfStatus(stored, expected); updateErr != nil {
		log.Printf("read replica %s: record the failure: %v", replica.ProjectID, updateErr)
		return
	}
	countFailedOperation(metrics.OperationCopy, replica.ProjectID, err)
}

// refuseSourceWithReplicas is the delete guard: a database that replicas stream from is not deleted, whatever
// path the delete takes, until they are gone. A replica that is only scheduled for deletion still counts: its
// restore needs the source until its grace ends, and the refusal says so.
func (s *ProvisioningService) refuseSourceWithReplicas(projectID string) error {
	replicas, err := s.replicasOf(projectID)
	if err != nil {
		return err
	}
	if len(replicas) == 0 {
		return nil
	}
	for _, replica := range replicas {
		if replica.Status == string(domain.StatusPendingDeletion) {
			return fmt.Errorf("%w (%s): read replica %s is scheduled for deletion%s", ErrSourceHasReplicas, projectID, replica.ProjectID, graceEnds(replica))
		}
	}
	return fmt.Errorf(parenFormat, ErrSourceHasReplicas, projectID)
}

// graceEnds says when a scheduled deletion's grace period ends, or nothing when the row does not say.
func graceEnds(replica *domain.DatabaseInstance) string {
	if replica.DeletionDueAt == nil {
		return ""
	}
	return " and stays until " + replica.DeletionDueAt.UTC().Format(time.RFC3339)
}

// ListReadReplicas lists the replicas of a project the caller already has access to.
func (s *ProvisioningService) ListReadReplicas(sourceID string) ([]*domain.DatabaseInstance, error) {
	source, err := s.store.FindByProjectID(sourceID)
	if err != nil || source == nil {
		return nil, fmt.Errorf(namedFormat, ErrProjectNotFound, sourceID)
	}
	return s.replicasOf(sourceID)
}

// ErrSourceStreams refuses a change to a database that read replicas stream from, which would cut their
// stream: restoring it in place re-renders its cluster and drops the replicas' logins, and a major upgrade
// breaks the stream. Delete the replicas first, then make the change.
var ErrSourceStreams = errors.New("this database has read replicas streaming from it: delete them before this change")

// refusedOnSourceWithReplicas are the operations ErrSourceStreams refuses.
var refusedOnSourceWithReplicas = map[ProjectOperation]bool{
	OperationRestore: true, OperationMajorUpgrade: true,
}

// refuseOnSourceWithReplicas is the guard behind holdProject. A store that cannot list replicas is an error,
// as it is for the delete guard: "none" from a store that never looked would let the change through.
func (s *ProvisioningService) refuseOnSourceWithReplicas(inst *domain.DatabaseInstance, op ProjectOperation) error {
	if inst.IsReadReplica() || !refusedOnSourceWithReplicas[op] {
		return nil
	}
	replicas, err := s.replicasOf(inst.ProjectID)
	if err != nil {
		return err
	}
	if len(replicas) > 0 {
		return fmt.Errorf("%w (%s, %s)", ErrSourceStreams, inst.ProjectID, op)
	}
	return nil
}

package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	namedFormat     = "%w: %s"
	namespaceFormat = "%s-%s"
	parenFormat     = "%w (%s)"
	replicaFailed   = "FAILED"
)

var (
	// ErrReplicaBuilderUnavailable is a create of a replica on a platform that cannot build one: no row is made.
	ErrReplicaBuilderUnavailable = errors.New("read replicas cannot be built on this platform yet")
	// ErrReplicaLimitReached is a source already holding as many replicas as its plan allows.
	ErrReplicaLimitReached = errors.New("this database has reached its plan's limit of read replicas")
	// ErrSourceHasReplicas refuses deleting a database that read replicas still stream from.
	ErrSourceHasReplicas = errors.New("this database has read replicas: delete them first")
)

// ReplicaBuilder builds the cluster of an admitted replica and brings it to ACTIVE, or returns why it could not.
// The replica's row exists and is PROVISIONING when it is called. Nothing in the platform implements it yet:
// the streaming role, replication slot, source pg_hba and network policy are still to be built (EXC-956).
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
	if err := domain.ValidateReplicaSource(source, source.OrgID); err != nil {
		return nil, err
	}
	if err := s.checkReplicaRoom(ctx, source); err != nil {
		return nil, err
	}
	replica, err := s.admitReplicaRow(source, req)
	if err != nil {
		return nil, err
	}
	builder := s.replicaBuilder
	buildCtx := context.WithoutCancel(ctx)
	s.startInBackground(func() { s.buildReplica(buildCtx, builder, replica, source) })
	return replica, nil
}

// checkReplicaRoom refuses a source that already has as many replicas as its plan allows.
func (s *ProvisioningService) checkReplicaRoom(ctx context.Context, source *domain.DatabaseInstance) error {
	tier, err := s.orgTier(ctx, source.OrgID)
	if err != nil {
		return err
	}
	plan, err := s.tierConfig(ctx, tier)
	if err != nil {
		return err
	}
	held, err := s.replicasOf(source.ProjectID)
	if err != nil {
		return err
	}
	if len(held) >= plan.MaxReplicas {
		return ErrReplicaLimitReached
	}
	return nil
}

// replicasOf lists the replicas of a project; a store that holds none reports none.
func (s *ProvisioningService) replicasOf(sourceID string) ([]*domain.DatabaseInstance, error) {
	reader, ok := s.store.(storage.ReplicaReader)
	if !ok {
		return nil, nil
	}
	replicas, err := reader.FindReplicasOf(sourceID)
	if err != nil {
		return nil, fmt.Errorf("%w: list replicas: %v", ErrProjectStoreUnavailable, err)
	}
	return replicas, nil
}

func (s *ProvisioningService) admitReplicaRow(source *domain.DatabaseInstance, req ReplicaRequest) (*domain.DatabaseInstance, error) {
	ref, err := s.generateUniqueProjectRef()
	if err != nil {
		return nil, err
	}
	name := req.Name
	if name == "" {
		name = source.ProjectName + " replica"
	}
	copies := 1
	replica := &domain.DatabaseInstance{
		ProjectID:       ref,
		Infra:           domain.NewInfraNames(ref),
		ProjectName:     name,
		OrgID:           source.OrgID,
		OwnerID:         req.OwnerID,
		Tier:            source.Tier,
		DeploymentMode:  source.DeploymentMode,
		Namespace:       fmt.Sprintf(namespaceFormat, source.OrgID, ref),
		Status:          "PROVISIONING",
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
	// No slot is taken, so the plain create is the whole admission.
	if err := s.store.Create(replica); err != nil {
		return nil, fmt.Errorf("%w: create replica: %v", ErrProjectStoreUnavailable, err)
	}
	return replica, nil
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
	stored.Status, stored.FailureReason = replicaFailed, err.Error()
	if updateErr := s.store.Update(stored); updateErr != nil {
		log.Printf("read replica %s: record the failure: %v", replica.ProjectID, updateErr)
	}
}

// refuseSourceWithReplicas is the delete guard: a database that replicas stream from is not deleted, whatever
// path the delete takes, until they are gone.
func (s *ProvisioningService) refuseSourceWithReplicas(projectID string) error {
	replicas, err := s.replicasOf(projectID)
	if err != nil {
		return err
	}
	if len(replicas) > 0 {
		return fmt.Errorf(parenFormat, ErrSourceHasReplicas, projectID)
	}
	return nil
}

// ListReadReplicas lists the replicas of a project the caller already has access to.
func (s *ProvisioningService) ListReadReplicas(sourceID string) ([]*domain.DatabaseInstance, error) {
	if source, err := s.store.FindByProjectID(sourceID); err != nil || source == nil {
		return nil, fmt.Errorf(namedFormat, ErrProjectNotFound, sourceID)
	}
	return s.replicasOf(sourceID)
}

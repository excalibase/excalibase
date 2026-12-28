package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// OperationCopies holds the project lease while its copies change (EXC-952).
const OperationCopies ProjectOperation = "copies change"

var (
	// ErrCopiesUnknown is returned for a database whose copies are not recorded
	// and cannot be read yet because its cluster does not exist.
	ErrCopiesUnknown = errors.New("the database's copies are not known yet; retry once it is created")
)

// copiesOf is how many copies the database runs: the recorded count, or for a
// row an older server wrote without one, the count its cluster runs, recorded
// once. It is never read from the plan.
func (s *ProvisioningService) copiesOf(ctx context.Context, inst *domain.DatabaseInstance) (int, error) {
	if inst.Copies != nil {
		return *inst.Copies, nil
	}
	copies, err := s.liveCopies(ctx, inst)
	if err != nil {
		return 0, err
	}
	if recorder, ok := s.store.(storage.ProjectCopiesStore); ok {
		if _, err := recorder.FillCopiesIfUnset(inst.ProjectID, copies); err != nil {
			log.Printf("WARN: record the copies of %s: %v", inst.ProjectID, err)
		}
	}
	inst.Copies = &copies
	return copies, nil
}

// liveCopies reads the copies from the running cluster. A project with no
// cluster of its own (no database, a single host, one that failed) runs one.
func (s *ProvisioningService) liveCopies(ctx context.Context, inst *domain.DatabaseInstance) (int, error) {
	if inst.Status == string(domain.StatusProvisioning) || inst.Status == string(domain.StatusRestoring) {
		return 0, ErrCopiesUnknown
	}
	if inst.NoDatabase || s.requireKubernetes(inst) != nil || inst.Status == string(domain.StageFailed) || domain.IsDeletionStatus(inst.Status) {
		return 1, nil
	}
	gvr, name, field := copiesCluster(inst)
	cluster, err := s.k8sClient.GetCRD(ctx, gvr, inst.Namespace, name)
	if err != nil {
		return 0, fmt.Errorf("read the copies of %s: %w", inst.ProjectID, err)
	}
	copies, _, _ := unstructured.NestedInt64(cluster.Object, "spec", field)
	return max(int(copies), 1), nil
}

// planKeepingCopies is the plan sized to the database's own copies, refused when
// the plan allows fewer. With per-database copies off the plan is returned as
// it is, so a plan change rescales as it always did.
func (s *ProvisioningService) planKeepingCopies(ctx context.Context, inst *domain.DatabaseInstance, plan config.TierConfig) (config.TierConfig, error) {
	if !s.perDatabaseCopies(ctx) {
		return plan, nil
	}
	copies, err := s.copiesOf(ctx, inst)
	if err != nil {
		return plan, err
	}
	if copies > plan.MaxCopies {
		return plan, fmt.Errorf("%w: this database runs %d copies and the plan allows %d", ErrCopiesAbovePlan, copies, plan.MaxCopies)
	}
	return plan.WithCopies(copies), nil
}

// recordPlanCopies makes the row say what a plan change left running when
// per-database copies are off, so the row never disagrees with the cluster.
func (s *ProvisioningService) recordPlanCopies(ctx context.Context, inst *domain.DatabaseInstance, plan config.TierConfig) error {
	if s.perDatabaseCopies(ctx) {
		return nil
	}
	recorder, ok := s.store.(storage.ProjectCopiesStore)
	if !ok {
		return nil
	}
	if err := recorder.UpdateCopiesIfStatus(inst.ProjectID, plan.Instances, inst.Status); err != nil {
		return fmt.Errorf("record the %d copies the plan runs: %w", plan.Instances, err)
	}
	return nil
}

// SetCopies changes how many copies a database runs, one per node. It
// refuses before anything changes: the engine's counts, the plan's maximum,
// the nodes and their room, then the plan budget, which it holds while the
// cluster is patched and gives back if the patch fails.
func (s *ProvisioningService) SetCopies(ctx context.Context, projectID string, copies int, options ...CopiesOption) error {
	if !s.perDatabaseCopies(ctx) {
		return ErrCopiesNotEnabled
	}
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return err
	}
	inst, release, err := s.holdProject(ctx, projectID, OperationCopies, requireActive)
	if err != nil {
		return err
	}
	defer release()
	if inst.DeploymentMode == domain.ModeDocker {
		return fmt.Errorf("%w (%d copies asked for)", ErrCopiesSingleHost, copies)
	}
	if err := s.requireKubernetes(inst); err != nil {
		return err
	}
	if !domain.ValidCopies(inst.DBType, copies) {
		return fmt.Errorf(wrappedPair, ErrInvalidCopies, domain.CopiesError(inst.DBType, copies))
	}
	if inst.DBType == domain.MySQL {
		return s.changeMySQLCopies(ctx, inst, copies, newCopiesChoices(options))
	}
	return s.changePostgresCopies(ctx, inst, copies)
}

// copiesPlan is the organization's plan for a copies change, refusing a count above its maximum.
func (s *ProvisioningService) copiesPlan(ctx context.Context, inst *domain.DatabaseInstance, copies int) (domain.TierType, error) {
	orgTier, err := s.orgTier(ctx, inst.OrgID)
	if err != nil {
		return "", err
	}
	plan, err := s.tierConfig(ctx, orgTier)
	if err != nil {
		return "", err
	}
	if copies > plan.MaxCopies {
		return "", fmt.Errorf("%w: the %s plan allows %d", ErrCopiesAbovePlan, orgTier, plan.MaxCopies)
	}
	return orgTier, nil
}

func (s *ProvisioningService) changePostgresCopies(ctx context.Context, inst *domain.DatabaseInstance, copies int) error {
	orgTier, err := s.copiesPlan(ctx, inst, copies)
	if err != nil {
		return err
	}
	current, err := s.copiesOf(ctx, inst)
	if err != nil {
		return err
	}
	if current == copies {
		return s.followCopies(ctx, inst, copies)
	}
	cluster, err := s.projectCluster(ctx, inst)
	if err != nil {
		return err
	}
	shape, disk, err := clusterShape(cluster, copies)
	if err != nil {
		return err
	}
	if copies > current {
		if err := s.admitMoreCopies(ctx, inst, cluster, shape, disk, orgTier); err != nil {
			return s.answerRefusedRoom(copiesAsk(orgTier, inst, shape, disk), err)
		}
	}
	putBack, err := s.reserveResize(ctx, inst, shape, disk)
	if err != nil {
		return err
	}
	write := func() error {
		// Read again while the storage is held: another change may have taken the room (EXC-1191).
		if copies > current {
			if err := s.requireRoomForPlan(ctx, inst, cluster, shape, disk); err != nil {
				return err
			}
		}
		return s.writeCopies(ctx, inst, cluster, copies)
	}
	what := fmt.Sprintf("changing the database to %d copies", copies)
	if err := s.reserveClusterChange(ctx, cluster, k8s.WithCopies(cluster, copies), what, write); err != nil {
		putBack()
		return fmt.Errorf("change the database to %d copies: %w", copies, s.answerRefusedRoom(copiesAsk(orgTier, inst, shape, disk), err))
	}
	revertCluster := func() error {
		return s.writeCopies(ctx, inst, nil, current)
	}
	if err := s.recordCopies(ctx, inst, copies, putBack, revertCluster); err != nil {
		return err
	}
	if copies > current {
		s.reportRoom(copiesAsk(orgTier, inst, shape, disk), false)
	}
	return s.followCopies(ctx, inst, copies)
}

// writeCopies sets the cluster's instance count. The operator and the platform's
// own loops also write the cluster, so a write that answers a conflict reads the
// cluster again and applies the count to that version (EXC-1153). first is the
// version already read, or nil to read it.
func (s *ProvisioningService) writeCopies(ctx context.Context, inst *domain.DatabaseInstance, first *unstructured.Unstructured, copies int) error {
	cluster := first
	var err error
	for attempt := 0; attempt < clusterUpdateAttempts; attempt++ {
		if cluster == nil {
			if cluster, err = s.projectCluster(ctx, inst); err != nil {
				return err
			}
		}
		err = s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, k8s.WithCopies(cluster, copies))
		if !apierrors.IsConflict(err) {
			return err
		}
		cluster = nil
	}
	return err
}

// CopiesFollower is a read address that follows a database's copies (EXC-954).
type CopiesFollower interface {
	FollowCopies(ctx context.Context, inst *domain.DatabaseInstance, copies int) error
}

// followCopies tells the read address the new count. A retry at the same count
// runs it again, so a read address that could not follow catches up.
func (s *ProvisioningService) followCopies(ctx context.Context, inst *domain.DatabaseInstance, copies int) error {
	follower, ok := s.endpoints.(CopiesFollower)
	if !ok {
		return nil
	}
	if err := follower.FollowCopies(ctx, inst, copies); err != nil {
		log.Printf("ERROR: the read address of %s did not follow %d copies: %v", inst.ProjectID, copies, err)
		return ErrReadAddressNotFollowed
	}
	return nil
}

// admitMoreCopies refuses more copies than the nodes can take, one per node: each node that must take
// a new copy needs the CPU, memory and the disk (the cluster's own) for it.
func (s *ProvisioningService) admitMoreCopies(ctx context.Context, inst *domain.DatabaseInstance,
	cluster *unstructured.Unstructured, shape config.TierConfig, disk string, orgTier domain.TierType) error {
	if err := s.RequireNodeCount(ctx, orgTier, shape.Instances); err != nil {
		return err
	}
	return s.requireRoomForPlan(ctx, inst, cluster, shape, disk)
}

// recordCopies writes the new count; when it cannot, the reservation and the
// cluster go back to the previous count so the row never says more than runs.
func (s *ProvisioningService) recordCopies(ctx context.Context, inst *domain.DatabaseInstance, copies int, putBack func(), revertCluster func() error) error {
	recorder, ok := s.store.(storage.ProjectCopiesStore)
	if !ok {
		putBack()
		return errors.Join(errors.New("the project store cannot record the copies"), revertCluster())
	}
	if err := recorder.UpdateCopiesIfStatus(inst.ProjectID, copies, inst.Status); err != nil {
		putBack()
		return errors.Join(fmt.Errorf(errRecordCopiesFmt, copies, err), revertCluster())
	}
	return nil
}

// clusterShape is the size one copy of the cluster has now, as a plan for that many copies.
func clusterShape(cluster *unstructured.Unstructured, copies int) (config.TierConfig, string, error) {
	cpu, _, _ := unstructured.NestedString(cluster.Object, "spec", resourcesField, resourceLimits, "cpu")
	memory, _, _ := unstructured.NestedString(cluster.Object, "spec", resourcesField, resourceLimits, resourceMemory)
	disk, err := k8s.ClusterPlanDisk(cluster)
	if err != nil {
		return config.TierConfig{}, "", err
	}
	return config.TierConfig{CPU: cpu, Memory: memory, Instances: copies}, disk.String(), nil
}

// offeredCopies is the most copies the organization's plan lets one database
// run, or 0 while per-database copies are off.
func (s *ProvisioningService) offeredCopies(ctx context.Context, orgTier domain.TierType) (int, error) {
	if !s.perDatabaseCopies(ctx) {
		return 0, nil
	}
	plan, err := s.tierConfig(ctx, orgTier)
	if err != nil {
		return 0, err
	}
	return plan.MaxCopies, nil
}

// RequireOrgCopiesWithin refuses a plan that allows fewer copies than one of the
// organization's databases runs, naming the databases in the way. With
// per-database copies off the plan decides as it always did.
func (s *ProvisioningService) RequireOrgCopiesWithin(ctx context.Context, orgID string, tier domain.TierType) error {
	if !s.perDatabaseCopies(ctx) {
		return nil
	}
	plan, err := s.tierConfig(ctx, tier)
	if err != nil {
		return err
	}
	all, err := s.store.FindAll()
	if err != nil {
		return err
	}
	var over []string
	for _, inst := range all {
		if inst.OrgID != orgID {
			continue
		}
		copies, err := s.copiesOf(ctx, inst)
		if err != nil {
			return fmt.Errorf("%w: copies of %s are unknown: %w", ErrCopiesUnknown, inst.ProjectID, err)
		}
		if copies > plan.MaxCopies {
			over = append(over, fmt.Sprintf("%s runs %d", inst.ProjectID, copies))
		}
	}
	if len(over) > 0 {
		return fmt.Errorf("%w: the %s plan allows %d, and %s", ErrCopiesAbovePlan, tier, plan.MaxCopies, strings.Join(over, ", "))
	}
	return nil
}

const (
	// wrappedPair joins a sentinel to the detail that explains it.
	wrappedPair       = "%w: %w"
	mocoReplicasField = "replicas"
	resourceLimits    = "limits"
	resourcesField    = "resources"
	resourceMemory    = "memory"
)

// copiesCluster names the cluster a database's copies live in and the spec field counting them.
func copiesCluster(inst *domain.DatabaseInstance) (schema.GroupVersionResource, string, string) {
	if inst.DBType == domain.MySQL {
		return k8s.MOCOClusterGVR, k8s.MySQLClusterName(inst.Infra), mocoReplicasField
	}
	return k8s.CNPGClusterGVR, inst.Infra.PostgresCluster(), cnpgInstancesField
}

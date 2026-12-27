package service

import (
	"context"
	"fmt"
	"maps"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// checkMySQLMove refuses a plan a MySQL database or the servers cannot take, before anything changes, and
// answers the disk the database has on it (EXC-1244). plan is the plan as MySQL runs it.
func (s *ProvisioningService) checkMySQLMove(ctx context.Context, inst *domain.DatabaseInstance, plan config.TierConfig) (string, error) {
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return "", fmt.Errorf(errGetCRDFmt, err)
	}
	// A move rewrites the servers' settings and restarts them; while copies fill that is refused (EXC-1012).
	if k8s.CopiesMarkOf(cluster) != k8s.CopiesSettled {
		return "", ErrCopiesStillFilling
	}
	current, err := k8s.MySQLPlanDisk(cluster)
	if err != nil {
		return "", err
	}
	within, err := diskWithinPlan(current, plan)
	if err != nil {
		return "", err
	}
	if !within {
		return "", fmt.Errorf("%w: the plan allows up to %s and the disk is %s", ErrDiskAbovePlanMax, plan.MaxStorageSize, current.String())
	}
	disk, err := s.planMySQLDisk(ctx, inst, cluster, plan)
	if err != nil {
		return "", err
	}
	// A move that could not be recorded left the cluster on the plan: repeating it asks for no room.
	if provisioner.MySQLClusterHasSize(cluster, plan, disk) {
		return disk, nil
	}
	return disk, s.requireRoomForMySQLPlan(ctx, inst, cluster, plan, disk)
}

// requireRoomForMySQLPlan is requireRoomForPlan for a MySQL cluster: enough servers have room for an
// instance of the plan's size and its disk.
func (s *ProvisioningService) requireRoomForMySQLPlan(ctx context.Context, inst *domain.DatabaseInstance,
	cluster *unstructured.Unstructured, plan config.TierConfig, disk string) error {
	hosts, err := s.podNodes(ctx, inst.Namespace, k8s.MySQLPodSelector(inst.Infra))
	if err != nil {
		return err
	}
	grown, err := k8s.WithMySQLDisk(cluster, disk)
	if err != nil {
		return err
	}
	// The servers hold volumes, so they are asked about volumes, room included.
	want, err := k8s.MySQLClusterDisk(grown)
	if err != nil {
		return err
	}
	have, err := k8s.MySQLClusterDisk(cluster)
	if err != nil {
		return err
	}
	ask, err := diskAskOf(s.databaseClass(inst, nil), want.String(), have.String())
	if err != nil {
		return err
	}
	if ask.Holds, err = s.k8sClient.ClaimNodes(ctx, inst.Namespace, cluster.GetName()); err != nil {
		return withDetail(ErrNodePlacementUnknown, "%v", err)
	}
	cpu, memory := k8s.MySQLClusterResources(cluster)
	return s.requireRoomOnNodes(ctx, hosts, plan, cpu, memory, ask)
}

// mysqlPlanRestarts is whether moving onto orgTier now would restart the servers: their CPU, memory or
// mysqld settings would change. A move that would be refused is reported as none: the refusal is what the
// caller then gets.
func (s *ProvisioningService) mysqlPlanRestarts(ctx context.Context, inst *domain.DatabaseInstance,
	orgTier domain.TierType, cluster *unstructured.Unstructured) bool {
	if inst.Tier == orgTier {
		return false
	}
	_, plan, err := s.tierChangePlan(ctx, inst, orgTier)
	if err != nil {
		return false
	}
	next, err := config.MySQLPlan(plan)
	if err != nil {
		return false
	}
	cpu, memory := k8s.MySQLClusterResources(cluster)
	if !sameQuantity(cpu, next.CPU) || !sameQuantity(memory, next.Memory) {
		return true
	}
	return s.mysqlSettingsChange(ctx, inst, cluster, next)
}

// mysqlSettingsChange is whether next gives other mysqld settings than the database's own plan. A plan
// that cannot be read counts as a change, so a restart is never left unsaid.
func (s *ProvisioningService) mysqlSettingsChange(ctx context.Context, inst *domain.DatabaseInstance,
	cluster *unstructured.Unstructured, next config.TierConfig) bool {
	disk, err := k8s.MySQLPlanDisk(cluster)
	if err != nil {
		return true
	}
	own, err := s.tierConfig(ctx, inst.Tier)
	if err != nil {
		return true
	}
	start, err := resource.ParseQuantity(next.StorageSize)
	if err != nil {
		return true
	}
	own.StorageSize = disk.String()
	if disk.Cmp(start) >= 0 {
		next.StorageSize = disk.String()
	}
	before, errBefore := k8s.MySQLSettings(own)
	after, errAfter := k8s.MySQLSettings(next)
	return errBefore != nil || errAfter != nil || !maps.Equal(before, after)
}

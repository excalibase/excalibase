package service

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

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
	maxCopies, err := s.mysqlMaxCopies(ctx, orgTier)
	if err != nil {
		return nil, err
	}
	return &ClusterSettings{
		ProjectID: inst.ProjectID, Tier: inst.Tier, OrgTier: orgTier,
		StorageSize: disk.String(), StorageStart: tier.StorageSize, StorageLimit: tier.MaxStorageSize,
		Instances: instances, CopiesWaitingForRoom: s.copiesWaitingForRoom(ctx, inst, k8s.MySQLPodSelector(inst.Infra)), CPU: cpu, Memory: memory,
		Parameters: map[string]string{}, TunableParameters: []string{},
		MaxCopies: maxCopies,
		// Every growth of a MySQL database changes its pod template, so its servers restart.
		GrowRestartsPrimary: instances < int64(maxCopies),
		ReadLoginOffered:    s.readLoginOffered(ctx, inst.ProjectID),
		PlanChangeRestarts:  instances <= 1 && s.mysqlPlanResizes(ctx, inst, orgTier, cluster),
		CopiesFilling:       k8s.CopiesMarkOf(cluster) != k8s.CopiesSettled,
		DiskGrowFailed:      s.diskGrowFailed(ctx, inst, "app.kubernetes.io/created-by=moco,app.kubernetes.io/instance="+cluster.GetName()),
	}, nil
}

// mysqlMaxCopies is the plan's maximum as a count MySQL runs.
func (s *ProvisioningService) mysqlMaxCopies(ctx context.Context, orgTier domain.TierType) (int, error) {
	most, err := s.offeredCopies(ctx, orgTier)
	for most > 0 && !domain.ValidCopies(domain.MySQL, most) {
		most--
	}
	return most, err
}

// mysqlPlanResizes is whether moving onto orgTier now would change the servers' CPU or memory. A move that
// would be refused is reported as none: the refusal is what the caller then gets.
func (s *ProvisioningService) mysqlPlanResizes(ctx context.Context, inst *domain.DatabaseInstance,
	orgTier domain.TierType, cluster *unstructured.Unstructured) bool {
	if inst.Tier == orgTier {
		return false
	}
	_, plan, err := s.tierChangePlan(ctx, inst, orgTier)
	if err != nil {
		return false
	}
	next, err := k8s.WithMySQLTier(cluster, plan, planDiskOf(inst, plan))
	if err != nil {
		return false
	}
	cpu, memory := k8s.MySQLClusterResources(cluster)
	nextCPU, nextMemory := k8s.MySQLClusterResources(next)
	return !sameQuantity(cpu, nextCPU) || !sameQuantity(memory, nextMemory)
}

// sameQuantity compares by value: "0.5" and "500m" are one size.
func sameQuantity(a, b string) bool {
	first, errFirst := resource.ParseQuantity(a)
	second, errSecond := resource.ParseQuantity(b)
	return errFirst == nil && errSecond == nil && first.Cmp(second) == 0
}

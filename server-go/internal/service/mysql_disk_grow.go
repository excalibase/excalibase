package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/api/resource"
)

// ErrCopiesStillFilling refuses a bigger disk or a plan move while new copies fill (EXC-1012).
var ErrCopiesStillFilling = errors.New("new copies are still filling, so the disk and plan cannot change until they are full; meanwhile you can " +
	"free room by dropping or emptying tables you do not need, or contact support")

// diskGrowth is one request for a bigger disk and what the project's plan allows.
type diskGrowth struct {
	size             string
	requested, limit resource.Quantity
	plan             string
}

func (g diskGrowth) requireLargerWithinPlan(current resource.Quantity, tier domain.TierType) error {
	if g.requested.Cmp(current) <= 0 {
		return fmt.Errorf("%w: the disk is %s and %s is not larger", ErrStorageShrink, current.String(), g.size)
	}
	if g.requested.Cmp(g.limit) > 0 {
		return fmt.Errorf("%w: the %s plan allows up to %s", ErrStorageAbovePlan, tier, g.plan)
	}
	return nil
}

// mysqlDiskGrower is the Kubernetes MySQL provisioner; a single host has no disk per database.
type mysqlDiskGrower interface {
	SetDisk(ctx context.Context, namespace, projectID, disk string) error
}

// resizeMySQLStorage is ResizeStorage for a MySQL project (EXC-1244), with the same checks: every server
// holding a copy has the room, and the platform's storage budget holds what the copies add.
func (s *ProvisioningService) resizeMySQLStorage(ctx context.Context, inst *domain.DatabaseInstance, ask diskGrowth) error {
	server, err := s.mysqlServerOf()
	if err != nil {
		return err
	}
	grower, ok := server.(mysqlDiskGrower)
	if !ok {
		return ErrNotForMySQL
	}
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return fmt.Errorf(errGetCRDFmt, err)
	}
	// What the plan allows is its disk; what the servers hold is the volume with its room (EXC-1260).
	current, err := k8s.MySQLPlanDisk(cluster)
	if err != nil {
		return err
	}
	if err := ask.requireLargerWithinPlan(current, inst.Tier); err != nil {
		return err
	}
	// While copies fill, the primary does not wait for them (EXC-1012): the database is not reshaped then.
	if k8s.CopiesMarkOf(cluster) != k8s.CopiesSettled {
		return ErrCopiesStillFilling
	}
	if err := s.k8sClient.ClusterVolumesExpandable(ctx, inst.Namespace, cluster.GetName()); err != nil {
		return err
	}
	grown, err := k8s.WithMySQLDisk(cluster, ask.size)
	if err != nil {
		return err
	}
	if err := s.requireMySQLDiskGrowth(ctx, inst, cluster, ask.size); err != nil {
		return err
	}
	before, err := k8s.MySQLClusterStorageBytes(cluster)
	if err != nil {
		return err
	}
	after, err := k8s.MySQLClusterStorageBytes(grown)
	if err != nil {
		return err
	}
	return s.storageBudget.Reserve(ctx, after-before, "growing the database's disk to "+ask.size, func() error {
		// Read again while the storage is held: another change may have taken the room (EXC-1191).
		if err := s.requireMySQLDiskGrowth(ctx, inst, cluster, ask.size); err != nil {
			return err
		}
		return s.growDisk(ctx, inst, ask.size, func() error {
			return grower.SetDisk(ctx, inst.Namespace, inst.ProjectID, ask.size)
		})
	})
}

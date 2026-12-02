package service

import (
	"context"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// changeMySQLCopies grows a MySQL database to 3 copies, one per node (EXC-953).
// MOCO cannot remove replicas, so fewer copies are refused with the way out.
func (s *ProvisioningService) changeMySQLCopies(ctx context.Context, inst *domain.DatabaseInstance, copies int) error {
	orgTier, err := s.copiesPlan(ctx, inst, copies)
	if err != nil {
		return err
	}
	current, err := s.copiesOf(ctx, inst)
	if err != nil || current == copies {
		return err
	}
	mysql, err := s.mysqlProvisioner()
	if err != nil {
		return err
	}
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.ProjectID))
	if err != nil {
		return fmt.Errorf(errGetCRDFmt, err)
	}
	next, err := k8s.WithMySQLCopies(cluster, copies)
	if err != nil {
		return err
	}
	cpu, memory := k8s.MySQLClusterResources(cluster)
	disk, err := k8s.MySQLClusterDisk(cluster)
	if err != nil {
		return err
	}
	shape := config.TierConfig{CPU: cpu, Memory: memory, Instances: copies}
	if err := s.admitMoreMySQLCopies(ctx, inst, orgTier, shape, cpu, memory); err != nil {
		return err
	}
	putBack, err := s.reserveResize(ctx, inst, shape, disk.String())
	if err != nil {
		return err
	}
	if err := s.k8sClient.UpdateCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, next); err != nil {
		putBack()
		return fmt.Errorf("change the database to %d copies: %w", copies, err)
	}
	if err := s.recordCopies(ctx, inst, copies, putBack, func() error {
		return s.k8sClient.UpdateCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, cluster)
	}); err != nil {
		return err
	}
	namespace, projectID := inst.Namespace, inst.ProjectID
	s.startInBackground(func() {
		if err := mysql.AwaitServing(context.WithoutCancel(ctx), namespace, projectID, copies); err != nil {
			log.Printf("WARN: %s on %d copies not observed serving: %v", projectID, copies, err)
		}
	})
	return nil
}

// admitMoreMySQLCopies refuses more copies than the nodes can take, one per node.
func (s *ProvisioningService) admitMoreMySQLCopies(ctx context.Context, inst *domain.DatabaseInstance,
	orgTier domain.TierType, shape config.TierConfig, cpu, memory string) error {
	if err := s.RequireNodeCount(ctx, orgTier, shape.Instances); err != nil {
		return err
	}
	hosts, err := s.podNodes(ctx, inst.Namespace, "app.kubernetes.io/name=mysql,app.kubernetes.io/instance="+k8s.MySQLClusterName(inst.ProjectID))
	if err != nil {
		return err
	}
	return s.requireRoomOnNodes(ctx, hosts, shape, cpu, memory)
}

package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// changeMySQLCopies grows a MySQL database to 3 copies, one per node (EXC-953).
// MOCO cannot remove replicas, so fewer copies are refused with the way out.
func (s *ProvisioningService) changeMySQLCopies(ctx context.Context, inst *domain.DatabaseInstance, copies int, choices copiesChoices) error {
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
	mysql, err := s.mysqlProvisioner()
	if err != nil {
		return err
	}
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return fmt.Errorf(errGetCRDFmt, err)
	}
	next, err := k8s.WithMySQLCopies(cluster, copies)
	if err != nil {
		return err
	}
	cpu, memory := k8s.MySQLClusterResources(cluster)
	disk, err := k8s.MySQLPlanDisk(cluster)
	if err != nil {
		return err
	}
	volume, err := k8s.MySQLClusterDisk(cluster)
	if err != nil {
		return err
	}
	shape := config.TierConfig{CPU: cpu, Memory: memory, Instances: copies}
	if err := s.admitMoreMySQLCopies(ctx, inst, orgTier, shape, cpu, memory, volume.String()); err != nil {
		return s.answerRefusedRoom(copiesAsk(orgTier, inst, shape, disk.String()), err)
	}
	if copies > current && !choices.acceptWritePause {
		return ErrWritePauseNotAccepted
	}
	putBack, err := s.reserveResize(ctx, inst, shape, disk.String())
	if err != nil {
		return err
	}
	if err := s.patchMySQLCopiesInBudget(ctx, inst, cluster, next, mysqlCopiesChange{orgTier: orgTier, shape: shape, disk: disk.String(), current: current, copies: copies}, putBack); err != nil {
		return s.answerRefusedRoom(copiesAsk(orgTier, inst, shape, disk.String()), err)
	}
	s.reportRoom(copiesAsk(orgTier, inst, shape, disk.String()), false)
	namespace, projectID := inst.Namespace, inst.ProjectID
	s.startInBackground(func() {
		if err := mysql.AwaitServing(context.WithoutCancel(ctx), namespace, projectID, copies); err != nil {
			log.Printf("WARN: %s on %d copies not observed serving: %v", projectID, copies, err)
		}
	})
	return s.followCopies(ctx, inst, copies)
}

// mysqlCopiesChange is a change of a MySQL database's copies that passed every check.
type mysqlCopiesChange struct {
	orgTier         domain.TierType
	shape           config.TierConfig
	disk            string
	current, copies int
}

// patchMySQLCopiesInBudget patches the copies while the storage they add is held in the platform's budget,
// reading the servers' room again first (EXC-1191).
func (s *ProvisioningService) patchMySQLCopiesInBudget(ctx context.Context, inst *domain.DatabaseInstance,
	cluster, next *unstructured.Unstructured, change mysqlCopiesChange, putBack func()) error {
	before, err := k8s.MySQLClusterStorageBytes(cluster)
	if err != nil {
		putBack()
		return err
	}
	after, err := k8s.MySQLClusterStorageBytes(next)
	if err != nil {
		putBack()
		return err
	}
	patched := false
	what := fmt.Sprintf("changing the MySQL database to %d copies", change.copies)
	err = s.storageBudget.Reserve(ctx, after-before, what, func() error {
		if change.copies > change.current {
			cpu, memory := k8s.MySQLClusterResources(cluster)
			if err := s.admitMoreMySQLCopies(ctx, inst, change.orgTier, change.shape, cpu, memory, change.disk); err != nil {
				return err
			}
		}
		patched = true
		return s.patchMySQLCopies(ctx, inst, change.current, change.copies, putBack)
	})
	if err != nil && !patched {
		putBack()
	}
	return err
}

// patchMySQLCopies prepares the primary, records the count and then patches the
// cluster: MOCO cannot take a patch back, so a primary that cannot be prepared
// or a count that cannot be written must stop the change before the cluster
// grows, and a patch that fails puts both back.
func (s *ProvisioningService) patchMySQLCopies(ctx context.Context, inst *domain.DatabaseInstance,
	current, copies int, putBack func()) error {
	recorder, ok := s.store.(storage.ProjectCopiesStore)
	if !ok {
		putBack()
		return errors.New("the project store cannot record the copies")
	}
	mysql, err := s.mysqlProvisioner()
	if err != nil {
		putBack()
		return err
	}
	if err := s.startFilling(ctx, inst, mysql); err != nil {
		putBack()
		return err
	}
	if err := recorder.UpdateCopiesIfStatus(inst.ProjectID, copies, inst.Status); err != nil {
		putBack()
		s.settleRefusedGrowth(ctx, inst)
		return fmt.Errorf(errRecordCopiesFmt, copies, err)
	}
	_, patchErr := s.updateMySQLCluster(ctx, inst, func(cluster *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		next, err := k8s.WithMySQLCopies(cluster, copies)
		if err != nil {
			return nil, err
		}
		return k8s.WithCopiesMark(next, k8s.CopiesFilling), nil
	})
	if patchErr == nil {
		return nil
	}
	putBack()
	undoErr := recorder.UpdateCopiesIfStatus(inst.ProjectID, current, inst.Status)
	s.settleRefusedGrowth(ctx, inst)
	return errors.Join(fmt.Errorf("change the database to %d copies: %w", copies, patchErr), undoErr)
}

// admitMoreMySQLCopies refuses more copies than the nodes can take, one per node.
func (s *ProvisioningService) admitMoreMySQLCopies(ctx context.Context, inst *domain.DatabaseInstance,
	orgTier domain.TierType, shape config.TierConfig, cpu, memory, disk string) error {
	if err := s.RequireNodeCount(ctx, orgTier, shape.Instances); err != nil {
		return err
	}
	hosts, err := s.podNodes(ctx, inst.Namespace, k8s.MySQLPodSelector(inst.Infra))
	if err != nil {
		return err
	}
	ask, err := diskAskOf(s.databaseClass(inst, nil), disk, disk)
	if err != nil {
		return err
	}
	if ask.Holds, err = s.k8sClient.ClaimNodes(ctx, inst.Namespace, k8s.MySQLClusterName(inst.Infra)); err != nil {
		return withDetail(ErrNodePlacementUnknown, "%v", err)
	}
	return s.requireRoomOnNodes(ctx, hosts, shape, cpu, memory, ask)
}

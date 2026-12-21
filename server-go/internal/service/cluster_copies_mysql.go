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
	disk, err := k8s.MySQLClusterDisk(cluster)
	if err != nil {
		return err
	}
	shape := config.TierConfig{CPU: cpu, Memory: memory, Instances: copies}
	if err := s.admitMoreMySQLCopies(ctx, inst, orgTier, shape, cpu, memory, disk.String()); err != nil {
		return err
	}
	if copies > current && !choices.acceptWritePause {
		return ErrWritePauseNotAccepted
	}
	putBack, err := s.reserveResize(ctx, inst, shape, disk.String())
	if err != nil {
		return err
	}
	if err := s.patchMySQLCopies(ctx, inst, next, current, copies, putBack); err != nil {
		return err
	}
	namespace, projectID := inst.Namespace, inst.ProjectID
	s.startInBackground(func() {
		if err := mysql.AwaitServing(context.WithoutCancel(ctx), namespace, projectID, copies); err != nil {
			log.Printf("WARN: %s on %d copies not observed serving: %v", projectID, copies, err)
		}
	})
	return s.followCopies(ctx, inst, copies)
}

// patchMySQLCopies records the count and then patches the cluster: MOCO cannot
// take a patch back, so a count that cannot be written must stop the change
// before the cluster grows, and a patch that fails puts the record back.
func (s *ProvisioningService) patchMySQLCopies(ctx context.Context, inst *domain.DatabaseInstance,
	next *unstructured.Unstructured, current, copies int, putBack func()) error {
	recorder, ok := s.store.(storage.ProjectCopiesStore)
	if !ok {
		putBack()
		return errors.New("the project store cannot record the copies")
	}
	if err := recorder.UpdateCopiesIfStatus(inst.ProjectID, copies, inst.Status); err != nil {
		putBack()
		return fmt.Errorf("record %d copies: %w", copies, err)
	}
	patchErr := s.k8sClient.UpdateCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, next)
	if patchErr == nil {
		return nil
	}
	putBack()
	undoErr := recorder.UpdateCopiesIfStatus(inst.ProjectID, current, inst.Status)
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
	return s.requireRoomOnNodes(ctx, hosts, shape, cpu, memory, ask)
}

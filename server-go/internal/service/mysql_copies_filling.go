package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// MOCO turns semi-sync on at the primary as soon as a cluster asks for three
// copies, before any of them exists, and the clone that fills them waits for
// the commits that wait for them: every write stops for good. So the primary is
// told not to wait for absent copies while they fill, under a mark on the
// cluster, and to wait again once both are connected (EXC-1012).

// ErrCopiesNotPrepared refuses a growth whose primary could not be told to go on writing while the copies fill.
var ErrCopiesNotPrepared = errors.New("the database could not be prepared for more copies and nothing was changed; try again in a few minutes")

const errRecordCopiesFmt = "record %d copies: %w"

var errCopiesChangedMeanwhile = errors.New("the copies changed meanwhile")

// copiesOverdueAfter is how long copies may fill before we are told.
const copiesOverdueAfter = 2 * time.Hour

// OnCopiesOverdue is told, at every look, which databases have carried a mark too long; none clears it.
func (s *ProvisioningService) OnCopiesOverdue(report func(projects []string)) {
	s.copiesOverdue = report
}

// noteOverdueCopies says loudly, once for each mark, that copies have not filled in time.
func (s *ProvisioningService) noteOverdueCopies(projectID string, cluster *unstructured.Unstructured) bool {
	since, ok := k8s.CopiesMarkedSince(cluster)
	if !ok || time.Since(since) < copiesOverdueAfter {
		return false
	}
	if _, said := s.overdueSaid.LoadOrStore(projectID+" "+since.String(), true); !said {
		log.Printf("ERROR: the new copies of %s have not filled for over two hours (since %s); its writes do not wait for them",
			projectID, since.Format(time.RFC3339))
	}
	return true
}

// updateMySQLCluster writes a change of the cluster, reading it again when
// another writer (MOCO writes its status) got there first.
func (s *ProvisioningService) updateMySQLCluster(ctx context.Context, inst *domain.DatabaseInstance,
	change func(*unstructured.Unstructured) (*unstructured.Unstructured, error)) (*unstructured.Unstructured, error) {
	var err error
	for attempt := 0; attempt < clusterUpdateAttempts; attempt++ {
		var cluster, next *unstructured.Unstructured
		if cluster, err = s.k8sClient.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra)); err != nil {
			return nil, fmt.Errorf(errGetCRDFmt, err)
		}
		if next, err = change(cluster); err != nil {
			return nil, err
		}
		if err = s.k8sClient.UpdateCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, next); !apierrors.IsConflict(err) {
			return next, err
		}
	}
	return nil, err
}

func (s *ProvisioningService) markCopies(ctx context.Context, inst *domain.DatabaseInstance, mark k8s.CopiesMark) (*unstructured.Unstructured, error) {
	return s.updateMySQLCluster(ctx, inst, func(cluster *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		return k8s.WithCopiesMark(cluster, mark), nil
	})
}

// startFilling marks the cluster and then stops its primary waiting for absent
// copies. In this order no server is ever left not waiting without a mark.
func (s *ProvisioningService) startFilling(ctx context.Context, inst *domain.DatabaseInstance, mysql *provisioner.MySQLProvisioner) error {
	// The caller reads the refusal alone; the cause names servers and stays in the log.
	cluster, err := s.markCopies(ctx, inst, k8s.CopiesFilling)
	if err != nil {
		log.Printf("ERROR: %s: mark the database for filling: %v", inst.ProjectID, err)
		return ErrCopiesNotPrepared
	}
	if err := mysql.SetWaitForCopies(ctx, inst.Namespace, k8s.MySQLPrimaryPod(cluster), false); err != nil {
		log.Printf("ERROR: %s: prepare the primary for filling: %v", inst.ProjectID, err)
		s.settleRefusedGrowth(ctx, inst)
		return ErrCopiesNotPrepared
	}
	log.Printf("INFO: %s is getting copies; its writes do not wait for them until both are connected", inst.ProjectID)
	return nil
}

// settleRefusedGrowth puts a growth that did not happen back at once; what it
// cannot do now the next tick does.
func (s *ProvisioningService) settleRefusedGrowth(ctx context.Context, inst *domain.DatabaseInstance) {
	ctx = context.WithoutCancel(ctx)
	// Read again: what the caller holds is from before it recorded anything.
	current, err := s.store.FindByProjectID(inst.ProjectID)
	// No row means the project was deleted meanwhile: there is nothing to put back.
	if err == nil && current != nil {
		err = s.TendCopiesFilling(ctx, current)
	}
	if err != nil {
		log.Printf("WARN: %s: put the wait for copies back: %v", inst.ProjectID, err)
	}
}

// ProjectsFillingCopies lists the running MySQL databases that carry a mark. A
// database that cannot be read is reported and does not hide the others.
func (s *ProvisioningService) ProjectsFillingCopies(ctx context.Context) ([]string, error) {
	instances, err := s.store.FindAll()
	if err != nil {
		return nil, fmt.Errorf(listProjectsFailed, err)
	}
	var marked, overdue []string
	var failed []error
	for _, inst := range instances {
		if inst.DBType != domain.MySQL || !runsOwnCluster(inst) {
			continue
		}
		cluster, err := s.k8sClient.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
		if err != nil {
			failed = append(failed, fmt.Errorf(errProjectFmt, inst.ProjectID, err))
			continue
		}
		if k8s.CopiesMarkOf(cluster) != k8s.CopiesSettled {
			marked = append(marked, inst.ProjectID)
			if s.noteOverdueCopies(inst.ProjectID, cluster) {
				overdue = append(overdue, inst.ProjectID)
			}
		}
	}
	// A database that could not be read may be overdue: then nothing is declared clear.
	if s.copiesOverdue != nil && (len(failed) == 0 || len(overdue) > 0) {
		s.copiesOverdue(overdue)
	}
	return marked, errors.Join(failed...)
}

// TendCopiesFilling takes a marked database one step on. The caller holds the
// project's lease.
func (s *ProvisioningService) TendCopiesFilling(ctx context.Context, inst *domain.DatabaseInstance) error {
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return fmt.Errorf(errGetCRDFmt, err)
	}
	mark := k8s.CopiesMarkOf(cluster)
	if mark == k8s.CopiesSettled {
		return nil
	}
	mysql, err := s.mysqlProvisioner()
	if err != nil {
		return err
	}
	replicas, _, _ := unstructured.NestedInt64(cluster.Object, "spec", mocoReplicasField)
	replicas = max(replicas, 1)
	// The record failing does not keep the database from being tended, but the mark stays until both agree.
	agreeErr := s.agreeWithRunningCopies(ctx, inst, cluster, int(replicas))
	return errors.Join(agreeErr, s.tendMarked(ctx, inst, mysql, cluster, mark, replicas, agreeErr == nil))
}

func (s *ProvisioningService) tendMarked(ctx context.Context, inst *domain.DatabaseInstance,
	mysql *provisioner.MySQLProvisioner, cluster *unstructured.Unstructured, mark k8s.CopiesMark, replicas int64, agreed bool) error {
	if replicas <= 1 {
		return s.waitForCopiesAgain(ctx, inst, mysql, 1, agreed)
	}
	if mark == k8s.CopiesRestoring {
		return s.waitForCopiesAgain(ctx, inst, mysql, replicas, agreed)
	}
	return s.tendFillingPrimary(ctx, inst, mysql, k8s.MySQLPrimaryPod(cluster), replicas, agreed)
}

// tendFillingPrimary stops a restarted primary waiting again while no copy is
// connected, and ends the filling once all copies are and one has caught up.
func (s *ProvisioningService) tendFillingPrimary(ctx context.Context, inst *domain.DatabaseInstance,
	mysql *provisioner.MySQLProvisioner, primary string, replicas int64, agreed bool) error {
	link, err := mysql.CopyLink(ctx, inst.Namespace, primary)
	if err != nil {
		return err
	}
	switch {
	case link.Waiting && int64(link.Connected) >= replicas-1:
		// Marked first: from here on nothing is ever told to stop waiting.
		if _, err := s.markCopies(ctx, inst, k8s.CopiesRestoring); err != nil {
			return fmt.Errorf("mark the copies full: %w", err)
		}
		log.Printf("INFO: the copies of %s are connected; its writes wait for them again", inst.ProjectID)
		return s.waitForCopiesAgain(ctx, inst, mysql, replicas, agreed)
	case link.Connected == 0 && link.WaitsForAbsentCopies:
		log.Printf("INFO: %s: the primary waits again with no copy connected (it restarted); stopping the wait", inst.ProjectID)
		return mysql.SetWaitForCopies(ctx, inst.Namespace, primary, false)
	}
	return nil
}

// waitForCopiesAgain sets every instance to wait, whichever is or becomes the
// primary. The mark is removed only when all of them said so, the record and the
// budget agreed, and the cluster still runs the count that was read.
func (s *ProvisioningService) waitForCopiesAgain(ctx context.Context, inst *domain.DatabaseInstance,
	mysql *provisioner.MySQLProvisioner, replicas int64, agreed bool) error {
	var failed []error
	for n := int64(0); n < replicas; n++ {
		if err := mysql.SetWaitForCopies(ctx, inst.Namespace, k8s.MySQLPodName(inst.Infra, n), true); err != nil {
			failed = append(failed, err)
		}
	}
	if len(failed) > 0 {
		return errors.Join(failed...)
	}
	if !agreed {
		return nil
	}
	_, err := s.updateMySQLCluster(ctx, inst, func(cluster *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		if now, _, _ := unstructured.NestedInt64(cluster.Object, "spec", mocoReplicasField); max(now, 1) != replicas {
			return nil, errCopiesChangedMeanwhile
		}
		return k8s.WithCopiesMark(cluster, k8s.CopiesSettled), nil
	})
	if err != nil {
		return fmt.Errorf("remove the copies mark: %w", err)
	}
	return nil
}

// agreeWithRunningCopies corrects the record and the plan budget of a growth that
// stopped half way or whose answer was lost: both follow what the cluster runs.
func (s *ProvisioningService) agreeWithRunningCopies(ctx context.Context, inst *domain.DatabaseInstance,
	cluster *unstructured.Unstructured, running int) error {
	recorder, ok := s.store.(storage.ProjectCopiesStore)
	if ok && inst.Copies != nil && *inst.Copies != running {
		if err := recorder.UpdateCopiesIfStatus(inst.ProjectID, running, inst.Status); err != nil {
			return fmt.Errorf(errRecordCopiesFmt, running, err)
		}
	}
	if s.reserver == nil {
		return nil
	}
	return s.recordRunningSize(ctx, inst, cluster, running)
}

// recordRunningSize writes down what the copies hold of the plan budget. It is not
// asked for: they run whether or not the budget would admit them today.
func (s *ProvisioningService) recordRunningSize(ctx context.Context, inst *domain.DatabaseInstance,
	cluster *unstructured.Unstructured, running int) error {
	disk, err := k8s.MySQLPlanDisk(cluster)
	if err != nil {
		return err
	}
	cpu, memory := k8s.MySQLClusterResources(cluster)
	size, err := resizeReservation(config.TierConfig{CPU: cpu, Memory: memory, Instances: running}, disk.String())
	if err != nil {
		if s.reserver.BudgetActive(ctx) {
			return err
		}
		log.Printf("WARN: plan budget: the size of %s is left unrecorded while the budget is off: %v", inst.ProjectID, err)
		return nil
	}
	if err := s.reserver.RestoreDatabaseSize(ctx, inst.ProjectID, size); err != nil {
		return fmt.Errorf("reserve %d copies: %w", running, err)
	}
	return nil
}

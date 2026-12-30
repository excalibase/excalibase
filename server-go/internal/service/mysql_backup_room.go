package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"log"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A MySQL backup stages its dump on a new volume the size of the database
// disk. With no server holding that much free, its pod never starts (EXC-1108).

// The words of these refusals are shown to the user.
var (
	ErrNoRoomForBackup        = errors.New("There is not enough free disk space right now to take a backup. Try again later or contact support.")
	ErrNoRoomForRestoreBackup = errors.New("There is not enough free disk space right now to take the backup a restore needs first, so nothing was changed. Try again later or contact support.")
	ErrBackupRoomUnknown      = errors.New("We could not check for free disk space right now, so no backup was started and nothing was changed. Try again in a few minutes.")
)

const (
	// unschedulableBackupGrace is how long a safety backup's pod may find no
	// server with room before the restore stops waiting for it.
	unschedulableBackupGrace = 2 * time.Minute
	// minSafetyBackupDeadline ends a safety backup the platform could not remove.
	minSafetyBackupDeadline = 30 * time.Minute
	abandonBackupTimeout    = 30 * time.Second
	// jobPodLabel is the label Kubernetes puts on a Job's pods.
	jobPodLabel = "job-name="
)

// workVolumeSizePath is where a volume claim asks for its size.
const resourceRequests = "requests"

var workVolumeSizePath = []string{resourcesField, resourceRequests, string(corev1.ResourceStorage)}

// backupRoomChecker is an adapter whose backups need free disk to start.
type backupRoomChecker interface {
	RequireBackupRoom(ctx context.Context, inst *domain.DatabaseInstance) error
}

// RequireBackupRoom refuses a backup whose work volume no server can hold.
// An install with no per-server report is not checked; a report that cannot
// be read is not room.
func (a *MySQLBackupAdapter) RequireBackupRoom(ctx context.Context, inst *domain.DatabaseInstance) error {
	class, ask, needed, err := a.workVolumeAsk(ctx, inst)
	if err != nil {
		return unknownBackupRoom(inst, err)
	}
	if !needed {
		return nil
	}
	room, err := a.kube.NodeVolumeRoom(ctx, class)
	if err != nil {
		return unknownBackupRoom(inst, err)
	}
	if room == nil {
		return nil
	}
	capacity, err := a.kube.GetClusterCapacity(ctx)
	if err != nil {
		return unknownBackupRoom(inst, err)
	}
	for _, node := range capacity.Nodes {
		if !node.Tainted && noDiskBecause(room, node.Name, false, ask) == "" {
			return nil
		}
	}
	log.Printf("INFO: backup of %s refused (per-server disk room): class=%s disk=%s", inst.ProjectID, class, gibibytes(ask.Want))
	return ErrNoRoomForBackup
}

func unknownBackupRoom(inst *domain.DatabaseInstance, cause error) error {
	log.Printf("WARN: backup of %s: read the free disk room: %v", inst.ProjectID, cause)
	return fmt.Errorf("%w (%w)", ErrBackupRoomUnknown, cause)
}

// workVolumeAsk reads the work volume from the CronJob the run is made from.
// Without a CronJob there is nothing to ask: starting the backup says so.
func (a *MySQLBackupAdapter) workVolumeAsk(ctx context.Context, inst *domain.DatabaseInstance) (string, diskAsk, bool, error) {
	name := k8s.MySQLBackupCronJobName(inst.Infra)
	exists, err := a.kube.CRDExists(ctx, k8s.CronJobGVR, inst.Namespace, name)
	if err != nil || !exists {
		return "", diskAsk{}, false, err
	}
	cron, err := a.kube.GetCRD(ctx, k8s.CronJobGVR, inst.Namespace, name)
	if err != nil {
		return "", diskAsk{}, false, err
	}
	volumes, _, err := unstructured.NestedSlice(cron.Object, "spec", "jobTemplate", "spec", "template", "spec", "volumes")
	if err != nil {
		return "", diskAsk{}, false, err
	}
	for _, raw := range volumes {
		volume, _ := raw.(map[string]interface{})
		claim, found, _ := unstructured.NestedMap(volume, "ephemeral", "volumeClaimTemplate", "spec")
		if !found {
			continue
		}
		class, _, _ := unstructured.NestedString(claim, "storageClassName")
		size, _, _ := unstructured.NestedString(claim, workVolumeSizePath...)
		ask, err := diskAskOf(class, size, "0")
		return class, ask, err == nil, err
	}
	return "", diskAsk{}, false, nil
}

// restoreRoomRefusal words a refused backup for the restore that needed it.
func restoreRoomRefusal(err error) error {
	if errors.Is(err, ErrNoRoomForBackup) {
		return ErrNoRoomForRestoreBackup
	}
	return err
}

// backupRoomWords is what a restore or copy says when disk room stopped its backup.
func backupRoomWords(err error) (string, bool) {
	for _, refusal := range []error{ErrNoRoomForRestoreBackup, ErrBackupRoomUnknown} {
		if errors.Is(err, refusal) {
			return refusal.Error(), true
		}
	}
	return "", false
}

// awaitSafetyBackup waits for the run, but not for a pod no server has room for.
func (a *MySQLBackupAdapter) awaitSafetyBackup(ctx context.Context, inst *domain.DatabaseInstance, jobName string) error {
	var stuckSince time.Time
	return a.poller.WaitUntilReady(ctx, "safety backup "+jobName, func(ctx context.Context) (bool, error) {
		status, err := a.BackupStatusOf(ctx, inst, jobName)
		if err != nil {
			log.Printf("in-place restore %s: read safety backup: %v", inst.ProjectID, err)
			return false, nil
		}
		switch status {
		case backupStatusFailed:
			return false, fmt.Errorf("backup %s failed", jobName)
		case backupStatusCompleted:
			return true, nil
		}
		pods, err := a.kube.GetPods(ctx, inst.Namespace, jobPodLabel+jobName)
		if err != nil {
			log.Printf("in-place restore %s: read the safety backup's pod: %v", inst.ProjectID, err)
			return false, nil
		}
		if !anyPodWaitsForRoom(pods) {
			stuckSince = time.Time{}
			return false, nil
		}
		if stuckSince.IsZero() {
			stuckSince = a.pollerNow()
		}
		if a.pollerNow().Sub(stuckSince) >= unschedulableBackupGrace {
			return false, ErrNoRoomForRestoreBackup
		}
		return false, nil
	})
}

func (a *MySQLBackupAdapter) pollerNow() time.Time {
	if a.poller.Now != nil {
		return a.poller.Now()
	}
	return time.Now()
}

// abandonBackup removes a safety backup nobody waits for any more, so it does
// not start later and write its volume. It outlives the caller's context.
func (a *MySQLBackupAdapter) abandonBackup(ctx context.Context, inst *domain.DatabaseInstance, jobName string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abandonBackupTimeout)
	defer cancel()
	if status, err := a.BackupStatusOf(ctx, inst, jobName); err == nil && status == backupStatusCompleted {
		return
	}
	if err := a.kube.DeleteJobWithPods(ctx, inst.Namespace, jobName); err != nil {
		log.Printf("ERROR: in-place restore %s: remove the abandoned backup: %v", inst.ProjectID, err)
	}
	if err := a.records.UpdateStatus(ctx, jobName, backupStatusFailed); err != nil {
		log.Printf("ERROR: in-place restore %s: mark the abandoned backup failed: %v", inst.ProjectID, err)
	}
}

func anyPodWaitsForRoom(pods []corev1.Pod) bool {
	for i := range pods {
		if podWaitsForRoom(&pods[i]) {
			return true
		}
	}
	return false
}

// TriggerRequestedBackup is a backup a user asked for: refused at once when
// it has nowhere to run.
func (s *BackupService) TriggerRequestedBackup(ctx context.Context, projectID string) (map[string]interface{}, error) {
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil {
		return nil, storage.ReadFailed(theProject, err)
	}
	if inst == nil {
		return nil, fmt.Errorf(errProjectNotFoundFmt, projectID)
	}
	if err := s.requireBackupRoom(ctx, inst); err != nil {
		return nil, err
	}
	return s.TriggerManualBackup(ctx, projectID)
}

// RequireRestoreBackupRoom refuses, before a job is filed, a restore or copy
// whose first backup has nowhere to run.
func (s *BackupService) RequireRestoreBackupRoom(ctx context.Context, inst *domain.DatabaseInstance) error {
	return restoreRoomRefusal(s.requireBackupRoom(ctx, inst))
}

func (s *BackupService) requireBackupRoom(ctx context.Context, inst *domain.DatabaseInstance) error {
	adapter, err := s.adapterFor(inst)
	if err != nil {
		return err
	}
	checker, ok := adapter.(backupRoomChecker)
	if !ok || !backupsOn(inst) || !adapter.BackupsConfigured() {
		return nil
	}
	return checker.RequireBackupRoom(ctx, inst)
}

package service

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// An in-place MySQL restore (ADR 0041 decision 6) rebuilds the project's
// cluster under the same name from its own prefix: the endpoint, vault
// records and backup policy stay; restore_in_place.go drives the contract.

var (
	_ InPlaceCluster            = (*MySQLBackupAdapter)(nil)
	_ ShutDatabase              = (*MySQLBackupAdapter)(nil)
	_ ReplacedDatabaseBackupper = (*MySQLBackupAdapter)(nil)
)

const (
	mysqlRestorePointKey = "restorePoint"
	// mysqlAskedTimeKey is whether the customer asked for that time, and not for a backup or the newest state.
	mysqlAskedTimeKey = "askedTime"
)

// InPlaceRecoveryTarget resolves req against the project's own runs.
func (a *MySQLBackupAdapter) InPlaceRecoveryTarget(ctx context.Context, inst *domain.DatabaseInstance, req domain.RestoreRequest) (map[string]interface{}, error) {
	req.Mode = domain.RestoreModeInPlace
	running, err := a.unfinishedBackups(ctx, inst, req)
	if err != nil {
		return nil, err
	}
	backups, marks, point, err := a.restorePoint(ctx, inst, req)
	if err != nil {
		return nil, err
	}
	// Before writes close and before the safety copy: a range that cannot be used costs no downtime.
	if _, _, err := a.restoreAt(ctx, inst, backups, marks, point); err != nil {
		return nil, err
	}
	memory := func() (string, error) { return a.clusterMemory(ctx, inst) }
	if err := a.requireHistoryFits(ctx, inst, mysqlHistory{backups, marks, true, running}, point, memory); err != nil {
		return nil, err
	}
	return map[string]interface{}{mysqlRestorePointKey: point.UTC().Format(time.RFC3339),
		mysqlAskedTimeKey: req.BackupID == "" && req.TargetTime != nil}, nil
}

// TakeSafetyBackup runs a backup now and waits for its run to be in the bucket.
// A run it gives up on is removed.
func (a *MySQLBackupAdapter) TakeSafetyBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	if err := a.RequireBackupRoom(ctx, inst); err != nil {
		return "", restoreRoomRefusal(err)
	}
	ref, err := a.triggerRun(ctx, inst, max(minSafetyBackupDeadline, 2*a.poller.Timeout), false)
	if err != nil {
		return "", err
	}
	if err := a.awaitSafetyBackup(ctx, inst, ref.ID); err != nil {
		a.abandonBackup(ctx, inst, ref.ID)
		return "", err
	}
	// Named by its trigger id, as the list names it (EXC-650), once its run
	// is in the bucket.
	if _, err := a.runOfJob(ctx, inst, ref.ID); err != nil {
		return "", err
	}
	return ref.ID, nil
}

// BackupReplaced takes a run of a rebuilt server now (EXC-1268): MOCO takes none before the next scheduled
// one, and nothing written meanwhile could be restored to. It waits for the schedule MOCO makes after the
// restore. A server that has noted a backup of its own was not rebuilt and is left alone.
func (a *MySQLBackupAdapter) BackupReplaced(ctx context.Context, inst *domain.DatabaseInstance) error {
	return a.poller.WaitUntilReady(ctx, "first backup of the rebuilt database", func(ctx context.Context) (bool, error) {
		err := a.backUpUnnoted(ctx, inst)
		if err != nil {
			log.Printf("in-place restore %s: back up the rebuilt database: %v; trying again", inst.ProjectID, err)
		}
		return err == nil, nil
	})
}

// backUpUnnoted starts a run of a server that has noted none and has none running.
func (a *MySQLBackupAdapter) backUpUnnoted(ctx context.Context, inst *domain.DatabaseInstance) error {
	cluster, err := a.kube.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return fmt.Errorf(readMySQLClusterOfFailed, inst.ProjectID, err)
	}
	if at, _, _ := unstructured.NestedString(cluster.Object, cnpgStatusField, mocoBackupField, "time"); at != "" {
		return nil
	}
	if running, err := a.backupRunning(ctx, inst); err != nil || running {
		return err
	}
	return a.TriggerAfterLoss(ctx, inst)
}

// runOfJob is the run a finished backup Job wrote: the one it started and
// finished around.
func (a *MySQLBackupAdapter) runOfJob(ctx context.Context, inst *domain.DatabaseInstance, jobName string) (string, error) {
	job, err := a.kube.GetCRD(ctx, k8s.JobGVR, inst.Namespace, jobName)
	if err != nil {
		return "", fmt.Errorf("read backup job %s: %w", jobName, err)
	}
	state := k8s.MySQLBackupJobState(job)
	backups, err := a.backups(ctx, inst)
	if err != nil {
		return "", err
	}
	for _, backup := range completedMySQLBackups(backups) {
		if !backup.At.Before(state.Started.Truncate(time.Second)) && !backup.At.After(state.Finished) {
			return backup.ID, nil
		}
	}
	return "", fmt.Errorf("backup job %s finished but its run is not in the bucket", jobName)
}

// AdmitCustomers hands a cluster ReplaceDatabase left shut to MOCO's clustering, which labels the primary for
// the Services and clones the replicas, and waits until it serves. See InPlaceCluster.
func (a *MySQLBackupAdapter) AdmitCustomers(ctx context.Context, inst *domain.DatabaseInstance) error {
	cluster, err := readCluster(ctx, a.kube, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil || cluster == nil {
		return fmt.Errorf(readMySQLClusterFailed, errOrNoCluster(err))
	}
	if !k8s.ShutForRestore(cluster) {
		return nil
	}
	// Read-only again, as the restore left it: MOCO labels a primary for the Services only when it has to
	// open it, and takes one it finds writable for one it has labelled already.
	run, err := a.primaryBatch(ctx, inst)
	if err != nil {
		return err
	}
	if err := mayGoOnRemoved(ctx); err != nil {
		return err
	}
	if err := stopMySQLWrites(ctx, run, mysqlStopWritesSQL); err != nil {
		return err
	}
	own, err := k8s.MySQLSettingsBeforeRestore(ctx, a.kube, cluster)
	if err != nil {
		return err
	}
	if err := a.letIn(ctx, inst, openWith(own)); err != nil {
		return err
	}
	// From here customers write to it, so a failure is finished later and never undone (EXC-1370).
	if err := a.awaitOpened(ctx, inst, mysqlReplicas(cluster), own != ""); err != nil {
		return fmt.Errorf(wrappedPair, errOpenedUnfinished, err)
	}
	return nil
}

// awaitOpened returns once the opened database serves and, where events were held, runs them again.
func (a *MySQLBackupAdapter) awaitOpened(ctx context.Context, inst *domain.DatabaseInstance, instances int, held bool) error {
	if err := a.mysql.AwaitRestored(ctx, a.poller, inst.Namespace, inst.ProjectID, instances); err != nil || !held {
		return err
	}
	return a.awaitEventsBack(ctx, a.poller, inst, instances)
}

// FinishOpening says whether a database a restore opened serves. See openingFinisher.
func (a *MySQLBackupAdapter) FinishOpening(ctx context.Context, inst *domain.DatabaseInstance) error {
	cluster, err := readCluster(ctx, a.kube, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return fmt.Errorf(readMySQLClusterFailed, err)
	}
	// No cluster serves nobody.
	if cluster == nil {
		return errNotOpened
	}
	// One being removed serves only until it is gone.
	if k8s.ShutForRestore(cluster) || cluster.GetDeletionTimestamp() != nil {
		return errNotOpened
	}
	settings, err := k8s.NamedMySQLSettings(ctx, a.kube, cluster)
	if err != nil {
		return err
	}
	poller := a.poller
	poller.Timeout = min(poller.Timeout, finishOpeningLimit)
	// With more copies events were never held, so no restart is waited for.
	if k8s.SetsScheduler(settings) || mysqlReplicas(cluster) > 1 {
		return a.mysql.AwaitRestored(ctx, poller, inst.Namespace, inst.ProjectID, mysqlReplicas(cluster))
	}
	// Nothing is switched on here: a server still to be restarted would have events off again (EXC-1370).
	return a.awaitEventsBack(ctx, poller, inst, mysqlReplicas(cluster))
}

// NeverOpened says the cluster there is one a restore rebuilt and admitted nobody to. See ShutDatabase.
func (a *MySQLBackupAdapter) NeverOpened(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	cluster, err := readCluster(ctx, a.kube, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return false, fmt.Errorf(readMySQLClusterFailed, err)
	}
	return cluster != nil && k8s.ShutForRestore(cluster), nil
}

// ReplaceDatabase deletes the project's cluster, waits until its pods and
// volumes are gone, and recreates it under the same name restored to target,
// shut until AdmitCustomers.
func (a *MySQLBackupAdapter) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	next, err := a.prepareReplacement(ctx, inst, target)
	if err != nil {
		return err
	}
	if err := a.removeCluster(ctx, inst); err != nil {
		return err
	}
	source := k8s.MySQLRestoreSource{
		Namespace: inst.Namespace, ProjectID: inst.ProjectID, Point: next.point,
		CredentialsSecret: k8s.MySQLBackupAccessName,
	}
	if err := mayGoOnRemoved(ctx); err != nil {
		return err
	}
	// Shut from the write that creates it: the dump brings the logins of its own time (EXC-1293).
	if err := a.mysql.ApplyRestore(ctx, k8s.WithRestoreShut(freshMySQLCluster(next.cluster)), source, next.job); err != nil {
		return err
	}
	if err := mayGoOnRemoved(ctx); err != nil {
		return err
	}
	if err := a.writeToShut(ctx, inst, next.tail); err != nil {
		return a.nameLostEvent(ctx, inst, next.point, err)
	}
	if err := a.mysql.LinkBackupPolicy(ctx, inst.Namespace, inst.ProjectID); err != nil {
		return err
	}
	if err := a.kube.DeleteSecret(ctx, inst.Namespace, inPlaceTemplateSecret(inst.Infra)); err != nil {
		log.Printf("in-place restore %s: remove the saved cluster definition: %v", inst.ProjectID, err)
	}
	return nil
}

// mysqlReplacement is all a replace needs, worked out while the database is still there.
type mysqlReplacement struct {
	cluster *unstructured.Unstructured
	job     k8s.MySQLBackupOpts
	point   time.Time
	tail    *mysqlTail
}

// prepareReplacement does everything that can fail before the database is removed. It removes nothing.
func (a *MySQLBackupAdapter) prepareReplacement(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) (mysqlReplacement, error) {
	var none mysqlReplacement
	raw, _ := target[mysqlRestorePointKey].(string)
	wanted, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return none, fmt.Errorf("in-place restore %s: unreadable restore point %q", inst.ProjectID, raw)
	}
	// Read now, after the safety backup: its run may have made the tail MOCO's.
	backups, marks, err := a.catalog(ctx, inst)
	if err != nil {
		return none, notReplaced(err)
	}
	// The backups may be others than at the first look.
	if asked, _ := target[mysqlAskedTimeKey].(bool); asked {
		if _, err := resolveMySQLRestorePoint(backups, marks, domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: wanted}}); err != nil {
			return none, notReplaced(fmt.Errorf("in-place restore %s: %w", inst.ProjectID, err))
		}
	}
	point, tail, err := a.restoreAt(ctx, inst, backups, marks, wanted)
	if err != nil {
		return none, notReplaced(fmt.Errorf("in-place restore %s: %w", inst.ProjectID, err))
	}
	template, err := a.clusterTemplate(ctx, inst)
	if err != nil {
		return none, notReplaced(err)
	}
	job, err := a.inPlaceJobOpts(inst, template)
	if err != nil {
		return none, notReplaced(err)
	}
	// Judged again on what will really be replayed.
	memory := func() (string, error) { return a.clusterMemory(ctx, inst) }
	if err := a.requireReplayFits(ctx, inst, backups, marks, wanted, memory); err != nil {
		return none, notReplaced(err)
	}
	held, err := k8s.HoldMySQLEvents(ctx, a.kube, template)
	if err != nil {
		return none, notReplaced(err)
	}
	return mysqlReplacement{cluster: held, job: job, point: point, tail: tail}, nil
}

// inPlaceJobOpts sizes the restore job from the cluster it rebuilds.
func (a *MySQLBackupAdapter) inPlaceJobOpts(inst *domain.DatabaseInstance, template *unstructured.Unstructured) (k8s.MySQLBackupOpts, error) {
	store, ok := a.storage.BackupStorage()
	if !ok {
		return k8s.MySQLBackupOpts{}, ErrBackupStorageNotConfigured
	}
	disk, err := k8s.MySQLClusterDisk(template)
	if err != nil {
		return k8s.MySQLBackupOpts{}, err
	}
	cpu, memory := k8s.MySQLClusterResources(template)
	class, _, _ := unstructured.NestedString(template.Object, "spec", "volumeClaimTemplates", "0", "spec", "storageClassName")
	return k8s.MySQLBackupOpts{
		ProjectID: inst.ProjectID, Namespace: inst.Namespace,
		Plan: config.TierConfig{Instances: int(mysqlReplicas(template)), CPU: cpu, Memory: memory},
		Disk: disk.String(), StorageClass: class, Store: a.mysql.BackupStore(store),
	}, nil
}

func mysqlReplicas(cluster *unstructured.Unstructured) int {
	replicas, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "replicas")
	return int(max(replicas, 1))
}

// freshMySQLCluster is the definition to create again: name, labels and spec,
// without the deleted object's identity, status, policy link or old restore.
func freshMySQLCluster(template *unstructured.Unstructured) *unstructured.Unstructured {
	spec, _, _ := unstructured.NestedMap(template.Object, "spec")
	delete(spec, "restore")
	delete(spec, "backupPolicyName")
	fresh := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": template.GetAPIVersion(), "kind": template.GetKind(), "spec": spec,
	}}
	fresh.SetName(template.GetName())
	fresh.SetNamespace(template.GetNamespace())
	fresh.SetLabels(template.GetLabels())
	// The volumes come back at their size, so the room they were made with stays recorded (EXC-1260).
	if room := template.GetAnnotations()[k8s.DiskRoomAnnotation]; room != "" {
		fresh.SetAnnotations(map[string]string{k8s.DiskRoomAnnotation: room})
	}
	return fresh
}

// clusterTemplate is the definition the replacement is built from. See
// replacementTemplate.
func (a *MySQLBackupAdapter) clusterTemplate(ctx context.Context, inst *domain.DatabaseInstance) (*unstructured.Unstructured, error) {
	return replacementTemplate(ctx, a.kube, k8s.MOCOClusterGVR, inst, k8s.MySQLClusterName(inst.Infra))
}

// DatabaseIdentity names the project's cluster. See DatabaseIdentifier.
func (a *MySQLBackupAdapter) DatabaseIdentity(ctx context.Context, inst *domain.DatabaseInstance) (string, bool, error) {
	return clusterIdentityOf(ctx, a.kube, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
}

// removeCluster deletes the cluster and waits until it, its pods, volumes and
// restore Job are gone: the replacement takes the same names.
func (a *MySQLBackupAdapter) removeCluster(ctx context.Context, inst *domain.DatabaseInstance) error {
	name := k8s.MySQLClusterName(inst.Infra)
	kind := shutMySQL
	kind.takesWrites = func(ctx context.Context) bool { return a.takesWrites(ctx, inst) }
	remove := func(ctx context.Context) error { return deleteShut(ctx, a.kube, kind, inst.Namespace, name) }
	if err := deleteClusterBy(ctx, a.kube, a.poller, k8s.MOCOClusterGVR, inst.Namespace, name, remove); err != nil {
		return err
	}
	return a.poller.WaitUntilClear(ctx, "cluster "+name+" removed", func(ctx context.Context) ([]string, error) {
		return a.clusterLeftovers(ctx, inst)
	})
}

func (a *MySQLBackupAdapter) clusterLeftovers(ctx context.Context, inst *domain.DatabaseInstance) ([]string, error) {
	left := []string{}
	cluster, restoreJob := k8s.MySQLClusterName(inst.Infra), k8s.MySQLRestoreJobName(inst.Infra)
	exists, err := a.kube.CRDExists(ctx, k8s.MOCOClusterGVR, inst.Namespace, cluster)
	if err != nil {
		return nil, err
	}
	if exists {
		left = append(left, "cluster "+cluster)
	}
	if exists, err = a.kube.CRDExists(ctx, k8s.JobGVR, inst.Namespace, restoreJob); err != nil {
		return nil, err
	}
	if exists {
		left = append(left, "job "+restoreJob)
	}
	pods, err := a.kube.GetPods(ctx, inst.Namespace, k8s.MySQLPodSelector(inst.Infra))
	if err != nil {
		return nil, err
	}
	for _, pod := range pods {
		left = append(left, "pod "+pod.Name)
	}
	claims, err := a.kube.ListPVCs(ctx, inst.Namespace)
	if err != nil {
		return nil, err
	}
	for _, claim := range claims {
		if strings.HasPrefix(claim, k8s.MySQLDataClaimPrefix(inst.Infra)) {
			left = append(left, "volume "+claim)
		}
	}
	return left, nil
}

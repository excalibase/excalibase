package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// MySQL keeps its binary logs until the platform removes them (expiry 0, EXC-1260). A file goes
// only when every transaction in it is uploaded, read back from the store, and applied by every
// copy. Anything unreadable removes nothing. A change reader added later must join this rule.
const mysqlKeptBinlogs = 2

// PurgeBinlogs removes from each instance the binlogs nothing needs any more. Only clusters made
// with disk room are touched; the others still expire their own.
func (a *MySQLBackupAdapter) PurgeBinlogs(ctx context.Context, inst *domain.DatabaseInstance) error {
	if a.streamer == nil {
		return errors.New("purging binlogs needs pod exec, which is not wired")
	}
	cluster, err := a.kube.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return fmt.Errorf(readMySQLClusterOfFailed, inst.ProjectID, err)
	}
	if offline, _, _ := unstructured.NestedBool(cluster.Object, "spec", mocoOfflineField); offline || !k8s.HasDiskRoom(cluster) {
		return nil
	}
	// Taken now, to be compared once the copies have answered.
	noted, _ := mysqlBackupSourceOf(cluster)
	uploaded := ""
	if backupsOn(inst) {
		if uploaded, err = a.uploadedGTIDs(ctx, inst, cluster); err != nil || uploaded == "" {
			return err
		}
	}
	pods, executed, err := a.executedByEveryCopy(ctx, inst, cluster)
	if err != nil {
		return err
	}
	// Asked last, so that a backup started meanwhile is seen.
	if unmoved, err := a.noBackupSince(ctx, inst, noted); err != nil || !unmoved {
		return err
	}
	needed := executed
	if uploaded != "" {
		needed = append(needed, uploaded)
	}
	for _, pod := range pods {
		if err := a.purgePod(ctx, inst.Namespace, pod, needed); err != nil {
			return err
		}
	}
	return nil
}

// uploadedGTIDs is every transaction the store is confirmed to hold, "" when it confirms none.
func (a *MySQLBackupAdapter) uploadedGTIDs(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) (string, error) {
	source, ok := mysqlBackupSourceOf(cluster)
	if !ok {
		return "", nil
	}
	store, objects, err := a.openReadWriter(ctx)
	if err != nil {
		return "", err
	}
	held, err := storeHoldsRun(ctx, objects, store.Bucket, inst, source.Run)
	if err != nil || !held {
		return "", err
	}
	dir := mysqlShippedPrefix(inst, source.Run)
	mark, err := a.shipMarkOf(ctx, objects, store.Bucket, dir)
	if err != nil || mark == nil || mark.Run != source.Run || mark.Server != source.Server {
		return "", err
	}
	// Only what was read back from the store counts (EXC-1283).
	if mark.Gap || mark.Checked != mark.NextBinlog {
		return "", nil
	}
	if stored, err := allStored(ctx, objects, store.Bucket, dir, mark); err != nil || !stored {
		return "", err
	}
	if tail, err := a.openTail(ctx, inst, cluster, source, store.Bucket, objects); err != nil || tail != nil {
		return "", err
	}
	// Everything before the file after the last uploaded one is in the dump or in the uploads.
	pod := k8s.MySQLPodName(inst.Infra, source.Index)
	return a.gtidsBefore(ctx, inst.Namespace, pod, mark.NextBinlog)
}

// allStored is whether every file the mark counts is still in the store.
func allStored(ctx context.Context, objects ObjectDeleter, bucket, dir string, mark *mysqlShipMark) (bool, error) {
	files, err := binlogRange(mark.FirstBinlog, mark.NextBinlog)
	if err != nil {
		return false, err
	}
	for _, file := range files {
		keys, _, err := objects.ListKeys(ctx, bucket, dir+file+".gz", "", 1)
		if err != nil {
			return false, fmt.Errorf("look for %s: %w", file, err)
		}
		if len(keys) == 0 {
			return false, nil
		}
	}
	return true, nil
}

// executedByEveryCopy is each instance and what it has applied; one that does not answer is an error.
func (a *MySQLBackupAdapter) executedByEveryCopy(ctx context.Context, inst *domain.DatabaseInstance,
	cluster *unstructured.Unstructured) (pods, executed []string, err error) {
	replicas, _, _ := unstructured.NestedInt64(cluster.Object, "spec", mocoReplicasField)
	// A shut cluster's replicas hold nothing and are cloned from the primary later: they need none of its files.
	if k8s.ShutForRestore(cluster) {
		replicas = 1
	}
	for index := range max(replicas, 1) {
		pod := k8s.MySQLPodName(inst.Infra, index)
		out, err := a.mysqlBatch(ctx, inst.Namespace, pod, mysqlExecutedSQL)
		if err != nil {
			return nil, nil, fmt.Errorf("read what %s has applied: %w", pod, err)
		}
		gtids, err := printedGTIDs(out)
		if err != nil {
			return nil, nil, err
		}
		pods, executed = append(pods, pod), append(executed, gtids)
	}
	return pods, executed, nil
}

// purgePod removes the pod's files older than the newest one everything before which is in every
// set of needed.
func (a *MySQLBackupAdapter) purgePod(ctx context.Context, namespace, pod string, needed []string) error {
	out, err := a.mysqlBatch(ctx, namespace, pod, mysqlBinlogsSQL)
	if err != nil {
		return fmt.Errorf("read the binlog list of %s: %w", pod, err)
	}
	var files []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		file, _, _ := strings.Cut(line, "\t")
		if _, err := binlogIndex(file); err != nil {
			return fmt.Errorf("unexpected binlog list on %s: %w", pod, err)
		}
		files = append(files, file)
	}
	// Files before files[i] go, so the last mysqlKeptBinlogs always stay.
	for i := len(files) - mysqlKeptBinlogs; i > 0; i-- {
		before, err := a.gtidsBefore(ctx, namespace, pod, files[i])
		if err != nil {
			return err
		}
		covered, err := a.allHold(ctx, namespace, pod, before, needed)
		if err != nil {
			return err
		}
		if covered {
			if _, err := a.mysqlBatch(ctx, namespace, pod, "PURGE BINARY LOGS TO '"+files[i]+"';\n"); err != nil {
				return fmt.Errorf("purge the binlogs on %s: %w", pod, err)
			}
			return nil
		}
	}
	return nil
}

// gtidsBefore is the file's Previous_gtids: every transaction in the files before it.
func (a *MySQLBackupAdapter) gtidsBefore(ctx context.Context, namespace, pod, file string) (string, error) {
	out, err := a.mysqlBatch(ctx, namespace, pod, "SHOW BINLOG EVENTS IN '"+file+"' LIMIT 1, 1;\n")
	if err != nil {
		return "", fmt.Errorf("read %s on %s: %w", file, pod, err)
	}
	fields := strings.Split(strings.TrimSpace(out), "\t")
	if len(fields) != 6 || fields[2] != "Previous_gtids" {
		return "", fmt.Errorf("unexpected start of %s on %s: %q", file, pod, out)
	}
	return printedGTIDs(fields[5])
}

// allHold says whether every set of needed holds all of gtids.
func (a *MySQLBackupAdapter) allHold(ctx context.Context, namespace, pod, gtids string, needed []string) (bool, error) {
	checks := make([]string, len(needed))
	for i, set := range needed {
		checks[i] = "GTID_SUBSET('" + gtids + "', '" + set + "')"
	}
	out, err := a.mysqlBatch(ctx, namespace, pod, "SELECT "+strings.Join(checks, " AND ")+";\n")
	if err != nil {
		return false, fmt.Errorf("compare the transactions on %s: %w", pod, err)
	}
	return strings.TrimSpace(out) == "1", nil
}

// printedGTIDs is a GTID set as the mysql client prints it, its line breaks escaped.
func printedGTIDs(out string) (string, error) {
	gtids := strings.ReplaceAll(strings.TrimSpace(out), `\n`, "")
	if !mysqlGTIDSet.MatchString(gtids) {
		return "", fmt.Errorf("unexpected GTID set %q", gtids)
	}
	return gtids, nil
}

// backupRunning is whether a backup job of the cluster has not ended. A backup notes the file its
// restore starts from before its dump, so nothing is removed until it is over; the logs pile up in
// the room meanwhile, and the disk guard acts if that gets short.
func (a *MySQLBackupAdapter) backupRunning(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	jobs, err := a.backupJobs(ctx, inst)
	if err != nil {
		return false, err
	}
	for _, job := range jobs {
		if k8s.MySQLBackupJobState(job).Phase == k8s.MySQLJobRunning {
			return true, nil
		}
	}
	return false, nil
}

// noBackupSince is whether no backup job runs and the cluster still notes the backup it noted when
// read. The jobs are asked first: a backup notes itself before its job ends.
func (a *MySQLBackupAdapter) noBackupSince(ctx context.Context, inst *domain.DatabaseInstance,
	noted mysqlBackupSource) (bool, error) {
	if running, err := a.backupRunning(ctx, inst); err != nil || running {
		return false, err
	}
	// With backups off nothing was judged by the noted run.
	if !backupsOn(inst) {
		return true, nil
	}
	now, err := a.kube.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return false, fmt.Errorf(readMySQLClusterOfFailed, inst.ProjectID, err)
	}
	source, _ := mysqlBackupSourceOf(now)
	return source == noted, nil
}

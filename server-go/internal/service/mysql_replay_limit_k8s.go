package service

import (
	"context"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// mysqlReplay is what a restore to a point would replay: nothing for a
// backup's own time, MOCO's saved binlogs of the run, or the shipped ones.
type mysqlReplay struct {
	sources []replaySource
	stopAt  time.Time
}

func mysqlReplayOf(inst *domain.DatabaseInstance, backups []mysqlBackup, marks map[string]mysqlShipMark, wanted time.Time) (mysqlReplay, error) {
	point, tail, err := mysqlRestoreAt(backups, marks, wanted)
	if err != nil {
		return mysqlReplay{}, err
	}
	var base mysqlBackup
	for _, backup := range completedMySQLBackups(backups) {
		if !backup.At.After(point) {
			base = backup
		}
	}
	if tail != nil {
		replay := mysqlReplay{stopAt: tail.stopAt}
		for _, object := range tail.files {
			replay.sources = append(replay.sources, replaySource{key: object.Key, size: object.Size, record: shippedRecordKey(object.Key)})
		}
		return replay, nil
	}
	if base.At.Equal(point) {
		return mysqlReplay{}, nil
	}
	prefix := k8s.MOCOBackupPrefix(inst.Namespace, inst.Infra)
	key := prefix + base.ID + "/" + k8s.MOCOBinlogFile
	// Kept apart from MOCO's run, whose directory its restore reads.
	record := prefix + replayRecordDir + "/" + base.ID + "/" + k8s.MOCOBinlogFile + replayRecordSuffix
	// A run's binlogs are written once, so their record needs no size to match.
	return mysqlReplay{sources: []replaySource{{key: key, size: base.BinlogSize, record: record, archive: true}}, stopAt: point}, nil
}

// requireReplayFits refuses a restore to wanted that would replay a change the
// server with memory cannot hold, naming the points that can be restored.
func (a *MySQLBackupAdapter) requireReplayFits(ctx context.Context, inst *domain.DatabaseInstance, backups []mysqlBackup,
	marks map[string]mysqlShipMark, wanted time.Time, memory func() (string, error)) error {
	replay, err := mysqlReplayOf(inst, backups, marks, wanted)
	if err != nil || len(replay.sources) == 0 {
		return err
	}
	size, err := memory()
	if err != nil {
		return err
	}
	limit, err := mysqlReplayLimit(size)
	if err != nil {
		return err
	}
	store, objects, err := a.openReadWriter(ctx)
	if err != nil {
		return err
	}
	bounded := a.bounded(objects)
	big, err := firstOversized(ctx, bounded, store.Bucket, replay.sources, replay.stopAt, limit)
	if err != nil {
		return replayUnchecked(err)
	}
	if big == nil {
		return nil
	}
	return replayRefusal(*big, limit, momentBefore(ctx, bounded, store.Bucket, inst, mysqlHistory{backups, marks}, big.At, limit), backupHolding(backups, big.Committed))
}

// mysqlHistory is a project's runs and how far their shipped binlogs reach.
type mysqlHistory struct {
	backups []mysqlBackup
	marks   map[string]mysqlShipMark
}

// momentBefore is the latest time that leaves the change out and can really be
// restored, zero when there is none.
func momentBefore(ctx context.Context, objects replayStore, bucket string, inst *domain.DatabaseInstance, history mysqlHistory,
	change time.Time, limit int64) time.Time {
	backups, marks := history.backups, history.marks
	moment := change.UTC().Truncate(time.Second)
	window, ok := mysqlRestoreWindow(backups, marks)
	if !ok || moment.Before(window.Earliest) {
		return time.Time{}
	}
	if _, err := pointInWindow(completedMySQLBackups(backups), marks, window, moment); err != nil {
		return time.Time{}
	}
	replay, err := mysqlReplayOf(inst, backups, marks, moment)
	if err != nil {
		return time.Time{}
	}
	if big, err := firstOversized(ctx, objects, bucket, replay.sources, replay.stopAt, limit); err != nil || big != nil {
		return time.Time{}
	}
	return moment
}

// backupHolding is the first completed backup taken after committed.
func backupHolding(backups []mysqlBackup, committed time.Time) string {
	for _, backup := range completedMySQLBackups(backups) {
		if backup.At.After(committed) {
			return strings.Clone(backup.ID)
		}
	}
	return ""
}

// clusterMemory is what each mysqld of the project's cluster is limited to. It
// reads the live cluster, or the definition a stopped replace left behind.
func (a *MySQLBackupAdapter) clusterMemory(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	cluster, err := readCluster(ctx, a.kube, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return "", err
	}
	if cluster == nil {
		if cluster, err = savedTemplate(ctx, a.kube, inst.Namespace, inPlaceTemplateSecret(inst.Infra)); err != nil {
			return "", err
		}
	}
	if cluster == nil {
		return "", ErrInPlaceNothingToRebuild
	}
	_, memory := k8s.MySQLClusterResources(cluster)
	return memory, nil
}

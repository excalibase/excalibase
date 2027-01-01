package service

import (
	"context"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// mysqlReplayOf is what a restore to wanted replays: nothing for a backup's own
// time, MOCO's saved binlogs of the run, or the shipped ones.
func mysqlReplayOf(inst *domain.DatabaseInstance, backups []mysqlBackup, marks map[string]mysqlShipMark, wanted time.Time) (replayRange, error) {
	point, tail, err := mysqlRestoreAt(backups, marks, wanted)
	if err != nil {
		return replayRange{}, err
	}
	var base mysqlBackup
	for _, backup := range completedMySQLBackups(backups) {
		if !backup.At.After(point) {
			base = backup
		}
	}
	if tail != nil {
		// The platform's replay leaves out what the dump holds; MOCO's sends all of its file.
		replay := replayRange{backup: base.span(), stopAt: tail.stopAt, since: heldByDumpAt(base.At)}
		for _, object := range tail.files {
			replay.sources = append(replay.sources, replaySource{key: object.Key, size: object.Size, record: shippedRecordKey(object.Key)})
		}
		return replay, nil
	}
	if base.At.Equal(point) {
		return replayRange{}, nil
	}
	prefix := k8s.MOCOBackupPrefix(inst.Namespace, inst.Infra)
	key := prefix + base.ID + "/" + k8s.MOCOBinlogFile
	// Kept apart from MOCO's run, whose directory its restore reads.
	record := prefix + replayRecordDir + "/" + base.ID + "/" + k8s.MOCOBinlogFile + replayRecordSuffix
	// A run's binlogs are written once, so their record needs no size to match.
	return replayRange{sources: []replaySource{{key: key, size: base.BinlogSize, record: record, archive: true}}, backup: base.span(), stopAt: point}, nil
}

// requireReplayFits refuses a restore to wanted that would leave changes out or
// replay one the server with memory cannot hold, naming the points that can be restored.
func (a *MySQLBackupAdapter) requireReplayFits(ctx context.Context, inst *domain.DatabaseInstance, backups []mysqlBackup,
	marks map[string]mysqlShipMark, wanted time.Time, memory func() (string, error)) error {
	return a.requireHistoryFits(ctx, inst, mysqlHistory{backups: backups, marks: marks}, wanted, memory)
}

func (a *MySQLBackupAdapter) requireHistoryFits(ctx context.Context, inst *domain.DatabaseInstance, history mysqlHistory,
	wanted time.Time, memory func() (string, error)) error {
	backups := history.backups
	replay, err := history.replayOf(inst, wanted)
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
	records, err := measuredRecords(ctx, bounded, store.Bucket, replay.sources)
	if err != nil {
		return replayUnchecked(err)
	}
	offered := func(moment time.Time) offeredTime {
		return a.offerAt(ctx, bounded, store.Bucket, inst, history, moment, limit)
	}
	if gap, lost := lostPoints(records, replay); lost {
		return lostChangesRefusal(gap, replay.backup.began, offered)
	}
	big := firstOversized(records, replay, limit)
	if big == nil {
		return nil
	}
	return replayRefusal(*big, limit, momentBefore(big.At, offered), backupHolding(backups, big.Committed))
}

// mysqlHistory is a project's runs and how far their shipped binlogs reach.
type mysqlHistory struct {
	backups []mysqlBackup
	marks   map[string]mysqlShipMark
	// safetyRunToCome is an in-place restore's: its safety backup saves the base run's binlogs before anything is
	// replayed, so MOCO replays them, and sends the whole file.
	safetyRunToCome bool
	// running is when each backup began that still runs.
	running []time.Time
}

func (h mysqlHistory) replayOf(inst *domain.DatabaseInstance, wanted time.Time) (replayRange, error) {
	replay, err := mysqlReplayOf(inst, h.backups, h.marks, wanted)
	if h.safetyRunToCome {
		// MOCO saves none of what the dump holds; the shipped files hold it too.
		replay.judgedAgain = !replay.since.IsZero()
		replay.since = time.Time{}
	}
	return replay, err
}

// momentBefore is the latest time that leaves the change out and can really be
// restored, empty when there is none.
func momentBefore(change time.Time, offered func(time.Time) offeredTime) offeredTime {
	return offered(change.UTC().Truncate(time.Second))
}

// offerAt is moment when that, asked for as a customer would, can really be restored.
func (a *MySQLBackupAdapter) offerAt(ctx context.Context, objects replayStore, bucket string, inst *domain.DatabaseInstance,
	history mysqlHistory, moment time.Time, limit int64) offeredTime {
	req := domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: moment}}
	if history.safetyRunToCome {
		req.Mode = domain.RestoreModeInPlace
	}
	point, err := resolveMySQLRestorePoint(history.backups, history.marks, req, history.running...)
	if err != nil {
		return ""
	}
	if _, _, err := a.restoreAt(ctx, inst, history.backups, history.marks, point); err != nil {
		return ""
	}
	replay, err := history.replayOf(inst, point)
	if err != nil {
		return ""
	}
	return offerOf(ctx, objects, bucket, replay, limit)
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

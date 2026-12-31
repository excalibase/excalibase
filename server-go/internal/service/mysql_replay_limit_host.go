package service

import (
	"context"
	"path"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// replayOf is what a single host's restore to point replays of the shipped binlogs.
func (a *HostMySQLBackupAdapter) replayOf(ctx context.Context, projectID string, point hostMySQLPoint) (replayRange, error) {
	replay := replayRange{backup: point.Base.span(), since: heldByDumpAt(point.Base.At), stopAt: point.Point}
	if !point.Replay {
		return replay, nil
	}
	load, err := a.planLoad(ctx, projectID, point)
	if err != nil {
		return replay, err
	}
	// Kept apart from the shipped files, whose directory shipping and retention read.
	records := a.projectPrefix(projectID) + replayRecordDir + "/" + point.Base.Server + "/"
	for _, object := range load.binlogs {
		replay.sources = append(replay.sources, replaySource{key: object.Key, size: object.SizeBytes, record: records + path.Base(object.Key) + replayRecordSuffix})
	}
	return replay, nil
}

// requireReplayFits refuses a restore to point that would leave changes out or
// replay one the server it builds cannot hold, naming the points that can be restored.
func (a *HostMySQLBackupAdapter) requireReplayFits(ctx context.Context, inst *domain.DatabaseInstance, runs []hostMySQLRun,
	marks map[string]hostMySQLShipMark, point hostMySQLPoint) error {
	replay, err := a.replayOf(ctx, inst.ProjectID, point)
	if err != nil || len(replay.sources) == 0 {
		return err
	}
	if a.plans == nil {
		return ErrRestorePlanNotConfigured
	}
	plan, err := a.plans.RestorePlan(ctx, inst)
	if err != nil {
		return err
	}
	sized, err := config.MySQLPlan(plan.Config)
	if err != nil {
		return err
	}
	limit, err := mysqlReplayLimit(sized.Memory)
	if err != nil {
		return err
	}
	records, err := measuredRecords(ctx, a.uploader, a.bucket, replay.sources)
	if err != nil {
		return replayUnchecked(err)
	}
	offered := func(moment time.Time) offeredTime { return a.offerAt(ctx, inst.ProjectID, runs, marks, moment, limit) }
	if gap, lost := lostPoints(records, replay); lost {
		return lostChangesRefusal(gap, replay.backup.began, offered)
	}
	big := firstOversized(records, replay, limit)
	if big == nil {
		return nil
	}
	return replayRefusal(*big, limit, momentBefore(big.At, offered), hostBackupHolding(runs, big.Committed))
}

// offerAt is moment when that, asked for as a customer would, can really be restored.
func (a *HostMySQLBackupAdapter) offerAt(ctx context.Context, projectID string, runs []hostMySQLRun,
	marks map[string]hostMySQLShipMark, moment time.Time, limit int64) offeredTime {
	point, err := resolveHostMySQLPoint(runs, marks, domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: moment}})
	if err != nil {
		return ""
	}
	replay, err := a.replayOf(ctx, projectID, point)
	if err != nil {
		return ""
	}
	return offerOf(ctx, a.uploader, a.bucket, replay, limit)
}

// hostBackupHolding is the first completed backup taken after committed.
func hostBackupHolding(runs []hostMySQLRun, committed time.Time) string {
	for _, run := range completedHostMySQLRuns(runs) {
		if run.At.After(committed) {
			return run.ID
		}
	}
	return ""
}

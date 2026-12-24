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
	replay := replayRange{since: heldByDumpAt(point.Base.At), stopAt: point.Point}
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

// requireReplayFits refuses a restore to point that would replay a change the
// server it builds cannot hold, naming the points that can be restored.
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
	big, err := firstOversized(ctx, a.uploader, a.bucket, replay, limit)
	if err != nil {
		return replayUnchecked(err)
	}
	if big == nil {
		return nil
	}
	return replayRefusal(*big, limit, a.momentBefore(ctx, inst.ProjectID, runs, marks, big.At, limit), hostBackupHolding(runs, big.Committed))
}

// momentBefore is the latest time that leaves the change out and can really be
// restored, zero when there is none.
func (a *HostMySQLBackupAdapter) momentBefore(ctx context.Context, projectID string, runs []hostMySQLRun,
	marks map[string]hostMySQLShipMark, change time.Time, limit int64) time.Time {
	moment := change.UTC().Truncate(time.Second)
	point, err := resolveHostMySQLPoint(runs, marks, domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: moment}})
	if err != nil {
		return time.Time{}
	}
	replay, err := a.replayOf(ctx, projectID, point)
	if err != nil {
		return time.Time{}
	}
	if big, err := firstOversized(ctx, a.uploader, a.bucket, replay, limit); err != nil || big != nil {
		return time.Time{}
	}
	return moment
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

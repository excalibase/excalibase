package service

import (
	"errors"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// What a job says once the database its restore left closed is no longer held closed: a project that is not
// running since, paused among them, is told only what the restore did.
const (
	restoreChangedNothingSaid = "the restore did not start and nothing was changed."
	restoreReopenedSaid       = restoreChangedNothingSaid + " The database is open again"
)

// asOfNow is job as its project stands now: a job is written once, and its project may move on after it. A
// project that cannot be read proves nothing, so the job stands.
func (o *RestoreOrchestrator) asOfNow(job *domain.RestoreJob) *domain.RestoreJob {
	closed := job.FailureReason == RestoreWritesStillStopped
	// A job stored with the sweep's words, by this server or an older one, may have been decided too early.
	abandoned := job.FailureReason == abandonedRestoreReason || job.FailureReason == RestoreOpeningUnknownReason
	if job.Mode != domain.RestoreModeInPlace || !closed && !abandoned {
		return job
	}
	row, err := o.projectOf(*job)
	if err != nil || row == nil {
		return job
	}
	now := *job
	if abandoned {
		status, reason := abandonedOutcome(job.ID, row)
		// A job that warned against a restore is never taken back to asking for one: the project may have
		// been restored since, which leaves nothing on record of this one.
		if job.FailureReason != RestoreOpeningUnknownReason || reason != abandonedRestoreReason {
			now.Status, now.FailureReason = status, reason
		}
		return &now
	}
	// The database its restore left closed may be open by now (EXC-1219).
	if row.Status == string(domain.StatusRestoring) {
		return job
	}
	now.FailureReason = restoreChangedNothingSaid
	if domain.IsActive(row.Status) {
		now.FailureReason = restoreReopenedSaid
	}
	return &now
}

// projectOf is the project of an in-place job, nil where there is none or nothing to read it from.
func (o *RestoreOrchestrator) projectOf(job domain.RestoreJob) (*domain.DatabaseInstance, error) {
	if o.instances == nil {
		return nil, nil
	}
	row, err := o.instances.FindByProjectID(job.NewProjectID)
	if errors.Is(err, storage.ErrProjectNotFound) {
		return nil, nil
	}
	return row, err
}

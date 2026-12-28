package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ErrRestoreTimeInFailedRestore refuses a point in time that only a failed restore's branch holds.
var ErrRestoreTimeInFailedRestore = errors.New("that time falls within an earlier restore of this project that did not succeed, so the database as it was then cannot be told apart from the failed attempt")

// InPlaceRestoreHistory is the record of a project's in-place restores, oldest first.
type InPlaceRestoreHistory interface {
	ListInPlaceRestoreJobs(ctx context.Context, projectID string) ([]domain.RestoreJob, error)
}

// SetRestoreHistory wires the record a restore to a time is checked against.
// Wiring only: called before the server serves, so it takes no lock.
func (a *K8sBackupAdapter) SetRestoreHistory(history InPlaceRestoreHistory) {
	a.restoreHistory = history
}

// restorePutBackStart begins both sentences of a restore that put the database back.
const restorePutBackStart = "the restore did not complete. The database is back"

// refusedTime is the refusal with the times around the branch: until is zero where the project has not gone on.
type refusedTime struct{ from, until time.Time }

func (r *refusedTime) Error() string {
	after := ""
	if !r.until.IsZero() {
		after = " or after " + r.until.UTC().Format(time.RFC3339)
	}
	return ErrRestoreTimeInFailedRestore.Error() + "; choose a time before " +
		r.from.UTC().Format(time.RFC3339) + after + ", or restore a backup"
}

func (r *refusedTime) Unwrap() error { return ErrRestoreTimeInFailedRestore }

// refuseAbandonedTime is EXC-1268: recovery to a time follows the newest branch that existed then, and a
// restore that failed leaves a branch the project never kept.
func (a *K8sBackupAdapter) refuseAbandonedTime(ctx context.Context, src *domain.DatabaseInstance, files []timelineFile, at time.Time) error {
	if a.restoreHistory == nil {
		return nil
	}
	jobs, err := a.restoreHistory.ListInPlaceRestoreJobs(ctx, src.ProjectID)
	if err != nil {
		return fmt.Errorf("read the project's earlier restores: %w", err)
	}
	finished := finishedRestores(src.RollbackLog)
	for i, job := range jobs {
		if job.Status == domain.RestoreStatusCompleted || !replacedTheDatabase(job) {
			continue
		}
		from, until := abandonedSpan(job, jobs[i+1:], files, finished)
		if !from.IsZero() && !at.Before(from) && (until.IsZero() || at.Before(until)) {
			return &refusedTime{from: from, until: until}
		}
	}
	return nil
}

// replacedTheDatabase says the job got as far as replacing: one that stopped earlier made no branch, whatever
// the archive gained afterwards.
func replacedTheDatabase(job domain.RestoreJob) bool {
	switch job.CurrentStep {
	case domain.RestoreStepReplacing, domain.RestoreStepChecking, domain.RestoreStepRollingBack:
		return true
	}
	return false
}

// latePromotion is how long after a job was failed its replacement may still promote. A branch made later is a
// switchover's or a failover's.
const latePromotion = 6 * time.Hour

// restoreClockMargin covers the store's clock, which dates the branches, against the database's, which dates
// the jobs.
const restoreClockMargin = 2 * time.Minute

// abandonedSpan is the times that only job's branches hold: from the first of them until the branch the project
// went on with. from is zero for a job that made none. later are the jobs after it.
//
// A job that put the database back, or whose database the project later ran on (finished), went on with its own
// last branch. Another may still promote after it was failed (its server died, or it timed out), and the project
// goes on only with the next restore that kept its database.
func abandonedSpan(job domain.RestoreJob, later []domain.RestoreJob, files []timelineFile,
	finished map[string]time.Time) (from, until time.Time) {
	started, ended := jobTimes(job)
	putBack := strings.HasPrefix(job.FailureReason, restorePutBackStart)
	finishedAt, ran := finished[job.ID]
	to := ended.Add(latePromotion)
	if putBack || ran {
		// A run that answered had made its branches. One whose server died may have promoted any time before
		// the project ran on it. A later branch is a failover's.
		seen := ended
		if job.FailureReason == abandonedRestoreReason && finishedAt.After(ended) {
			seen = finishedAt
		}
		if made := seen.Add(restoreClockMargin); made.Before(to) {
			to = made
		}
	}
	if len(later) > 0 {
		if next, _ := jobTimes(later[0]); next.Before(to) {
			to = next
		}
	}
	from, last := branchesBetween(files, started.Add(-restoreClockMargin), to)
	if from.IsZero() || putBack || ran {
		return from, last
	}
	return from, nextKeptBranch(later, files, finished)
}

// nextKeptBranch is the branch of the first of jobs whose database the project kept, zero where none did.
func nextKeptBranch(jobs []domain.RestoreJob, files []timelineFile, finished map[string]time.Time) time.Time {
	for i, job := range jobs {
		if job.Status == domain.RestoreStatusCompleted {
			began, done := jobTimes(job)
			_, branch := branchesBetween(files, began.Add(-restoreClockMargin), done.Add(restoreClockMargin))
			return branch
		}
		_, ran := finished[job.ID]
		if replacedTheDatabase(job) && (ran || strings.HasPrefix(job.FailureReason, restorePutBackStart)) {
			if _, branch := abandonedSpan(job, jobs[i+1:], files, finished); !branch.IsZero() {
				return branch
			}
		}
	}
	return time.Time{}
}

// jobTimes are when the job began and last changed; zero, which no branch is near, where unreadable.
func jobTimes(job domain.RestoreJob) (started, ended time.Time) {
	started, _ = time.Parse(time.RFC3339, job.CreatedAt)
	ended, _ = time.Parse(time.RFC3339, job.UpdatedAt)
	return started, ended
}

// branchesBetween is the first and last branch made from from and before to; zero answers are no branch.
func branchesBetween(files []timelineFile, from, to time.Time) (first, last time.Time) {
	for _, file := range files {
		born := file.written
		if born.Before(from) || !born.Before(to) {
			continue
		}
		if first.IsZero() || born.Before(first) {
			first = born
		}
		if born.After(last) {
			last = born
		}
	}
	return first, last
}

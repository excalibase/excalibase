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
var ErrRestoreTimeInFailedRestore = errors.New("that time falls within an earlier restore of this project that did not succeed, so the database as it was then cannot be told apart from the failed attempt; choose another time, or restore a backup")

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

// refuseAbandonedTime is EXC-1268: recovery to a time follows the newest branch that existed then, and a
// restore that failed leaves a branch the project never kept.
func (a *K8sBackupAdapter) refuseAbandonedTime(ctx context.Context, projectID string, files []timelineFile, at time.Time) error {
	if a.restoreHistory == nil {
		return nil
	}
	jobs, err := a.restoreHistory.ListInPlaceRestoreJobs(ctx, projectID)
	if err != nil {
		return fmt.Errorf("read the project's earlier restores: %w", err)
	}
	for _, job := range jobs {
		if job.Status != domain.RestoreStatusCompleted && onAbandonedBranch(job, files, at) {
			return ErrRestoreTimeInFailedRestore
		}
	}
	return nil
}

// onAbandonedBranch says at lies between the first branch job made and the one the project went on with. A job
// that put the database back went on with its own last branch; one that left the project stopped, with the next
// branch made after it, if any. A job that made no branch replaced nothing.
func onAbandonedBranch(job domain.RestoreJob, files []timelineFile, at time.Time) bool {
	started, startErr := time.Parse(time.RFC3339, job.CreatedAt)
	ended, endErr := time.Parse(time.RFC3339, job.UpdatedAt)
	if startErr != nil || endErr != nil {
		return false
	}
	// The job's times are cut to the second.
	first, last, next := branchesAround(files, started, ended.Add(time.Second))
	if first.IsZero() || at.Before(first) {
		return false
	}
	if strings.HasPrefix(job.FailureReason, restorePutBackStart) {
		return at.Before(last)
	}
	return next.IsZero() || at.Before(next)
}

// branchesAround is the first and last branch made between from and to, and the first one made after to; zero
// where there is none.
func branchesAround(files []timelineFile, from, to time.Time) (first, last, next time.Time) {
	for _, file := range files {
		born := file.written
		switch {
		case born.Before(from):
		case born.After(to):
			next = earliest(next, born)
		default:
			first = earliest(first, born)
			if born.After(last) {
				last = born
			}
		}
	}
	return first, last, next
}

// earliest is the earlier of the two times; a zero a is no time yet.
func earliest(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

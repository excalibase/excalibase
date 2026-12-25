package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type restoreHistory struct {
	jobs []domain.RestoreJob
	err  error
}

func (h restoreHistory) ListInPlaceRestoreJobs(context.Context, string) ([]domain.RestoreJob, error) {
	return h.jobs, h.err
}

func inPlaceJob(status, reason string, from, to time.Time) domain.RestoreJob {
	return domain.RestoreJob{Mode: domain.RestoreModeInPlace, Status: status, FailureReason: reason,
		CurrentStep: domain.RestoreStepReplacing,
		CreatedAt:   from.Format(time.RFC3339), UpdatedAt: to.Format(time.RFC3339)}
}

// forkedAt is an archive with one backup on timeline 1 and a branch born at each time given, all off timeline 1.
func forkedAt(born ...time.Time) *fakeArchive {
	f := &fakeArchive{objects: map[string]fakeArchiveObject{}}
	f.backup(srcArchive, "20261217T104836", 1, "0/5000120", decDay(10, 49))
	for i, at := range born {
		f.fork(srcArchive, i+2, at, "1\t0/79001390\tbefore 2026-12-17 16:39:00+00\n")
	}
	return f
}

func restoreAtTime(t *testing.T, archive *fakeArchive, history restoreHistory, at time.Time) (map[string]interface{}, error) {
	t.Helper()
	adapter, _ := inPlaceAdapter(t, "completed")
	adapter.SetRestoreTargetGuard(refusingGuard{})
	adapter.SetArchiveReader(reading(archive))
	adapter.SetRestoreHistory(history)
	return adapter.InPlaceRecoveryTarget(context.Background(), backedUpSource(), domain.RestoreRequest{TargetTime: zonedAt(at)})
}

var (
	putBackReason    = "the restore did not complete. The database is back as it was when writes were stopped for the restore, at x (safety backup y)"
	notPutBackReason = "the restore did not complete and the database could not be put back automatically; its data from just before the restore is in backup y — restore that backup into this project"
)

// EXC-1268: a restore that failed leaves a branch in the archive that the project never kept. A time on it must
// not be restored as if it were the project's history.
func TestATimeOnAFailedRestoresBranchIsRefused(t *testing.T) {
	// Replaced at 12:02 (timeline 2), put back at 12:10 (timeline 3).
	putBack := []domain.RestoreJob{inPlaceJob(domain.RestoreStatusFailed, putBackReason, decDay(12, 0), decDay(12, 12))}
	// Replaced at 12:02 and left stopped; restored again at 15:00 (timeline 3).
	stopped := []domain.RestoreJob{
		inPlaceJob(domain.RestoreStatusFailed, notPutBackReason, decDay(12, 0), decDay(12, 12)),
		inPlaceJob(domain.RestoreStatusCompleted, "", decDay(14, 50), decDay(15, 5)),
	}
	cases := map[string]struct {
		born    []time.Time
		jobs    []domain.RestoreJob
		at      time.Time
		refused bool
	}{
		"during the failed attempt":         {[]time.Time{decDay(12, 2), decDay(12, 10)}, putBack, decDay(12, 5), true},
		"after it was put back":             {[]time.Time{decDay(12, 2), decDay(12, 10)}, putBack, decDay(12, 11), false},
		"long after it was put back":        {[]time.Time{decDay(12, 2), decDay(12, 10)}, putBack, decDay(18, 0), false},
		"before the failed attempt":         {[]time.Time{decDay(12, 2), decDay(12, 10)}, putBack, decDay(11, 0), false},
		"only the way back branched":        {[]time.Time{decDay(12, 10)}, putBack, decDay(12, 11), false},
		"left stopped":                      {[]time.Time{decDay(12, 2)}, stopped[:1], decDay(20, 0), true},
		"left stopped, before the next one": {[]time.Time{decDay(12, 2), decDay(15, 0)}, stopped, decDay(13, 0), true},
		"left stopped, after the next one":  {[]time.Time{decDay(12, 2), decDay(15, 0)}, stopped, decDay(16, 0), false},
		"a failure that replaced nothing":   {nil, stopped[:1], decDay(12, 5), false},
		"branched within the last second":   {[]time.Time{decDay(12, 12).Add(500 * time.Millisecond)}, stopped[:1], decDay(20, 0), true},
		// The server died, or the job timed out, and the replacement promoted after the job was failed.
		"promoted after the job was failed": {[]time.Time{decDay(12, 30)}, stopped[:1], decDay(20, 0), true},
		"promoted late, restored again":     {[]time.Time{decDay(12, 30), decDay(15, 0)}, stopped, decDay(13, 0), true},
		// The store's clock runs ahead of, or behind, the database's.
		"put back, the store's clock ahead":  {[]time.Time{decDay(12, 2).Add(40 * time.Second), decDay(12, 12).Add(40 * time.Second)}, putBack, decDay(12, 5), true},
		"put back, the store's clock behind": {[]time.Time{decDay(11, 59).Add(30 * time.Second), decDay(12, 10)}, putBack, decDay(12, 5), true},
		"a later restore's branch is not a refused one's": {[]time.Time{decDay(15, 2), decDay(15, 10)}, []domain.RestoreJob{
			inPlaceJob(domain.RestoreStatusFailed, "refused", decDay(12, 0), decDay(12, 0)),
			inPlaceJob(domain.RestoreStatusFailed, putBackReason, decDay(15, 0), decDay(15, 12))}, decDay(18, 0), false},
		"left stopped, a retry failed, then one succeeded": {[]time.Time{decDay(12, 2), decDay(15, 0)}, []domain.RestoreJob{stopped[0],
			inPlaceJob(domain.RestoreStatusFailed, "refused", decDay(13, 0), decDay(13, 1)), stopped[1]}, decDay(16, 0), false},
		// A switchover or a failover makes a branch too, and is nobody's failed restore.
		"a failover days after a failure that replaced nothing": {[]time.Time{decDay(72, 0)},
			[]domain.RestoreJob{reached(domain.RestoreStepSafetyBackup, stopped[0])}, decDay(80, 0), false},
		"a failover just after a failure that replaced nothing": {[]time.Time{decDay(12, 30)},
			[]domain.RestoreJob{reached(domain.RestoreStepSafetyBackup, stopped[0])}, decDay(20, 0), false},
		"a failover days after a replace that made no branch": {[]time.Time{decDay(72, 0)}, stopped[:1], decDay(80, 0), false},
		"failed while checking": {[]time.Time{decDay(12, 2)},
			[]domain.RestoreJob{reached(domain.RestoreStepChecking, stopped[0])}, decDay(20, 0), true},
		"failed while rolling back": {[]time.Time{decDay(12, 2)},
			[]domain.RestoreJob{reached(domain.RestoreStepRollingBack, stopped[0])}, decDay(20, 0), true},
		"a restore that succeeded": {[]time.Time{decDay(12, 2)}, []domain.RestoreJob{inPlaceJob(domain.RestoreStatusCompleted, "", decDay(12, 0), decDay(12, 12))}, decDay(12, 5), false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := restoreAtTime(t, forkedAt(c.born...), restoreHistory{jobs: c.jobs}, c.at)
			if errors.Is(err, ErrRestoreTimeInFailedRestore) != c.refused {
				t.Fatalf("refused=%v, got %v", c.refused, err)
			}
			if c.refused && (publicRestoreFailure(err) != err.Error() || !strings.Contains(err.Error(), "choose a time before 2026-12-17T")) {
				t.Errorf("the user reads the refusal: %q", publicRestoreFailure(err))
			}
		})
	}
}

// Without the record of earlier restores nothing proves the time is good.
func TestATimeIsNotRestoredWhenEarlierRestoresCannotBeRead(t *testing.T) {
	_, err := restoreAtTime(t, forkedAt(decDay(12, 2)), restoreHistory{err: errors.New("db down")}, decDay(12, 5))
	if err == nil {
		t.Fatal("restored without knowing what failed")
	}
}

func TestBothPutBackSentencesAreRecognised(t *testing.T) {
	for _, format := range []string{RestorePutBackFormat, RestorePutBackFormatBefore} {
		if !strings.HasPrefix(format, restorePutBackStart) {
			t.Errorf("not recognised: %s", format)
		}
	}
}

// The sentence names the times that can be restored.
func TestTheRefusalNamesTheTimesThatWork(t *testing.T) {
	jobs := []domain.RestoreJob{inPlaceJob(domain.RestoreStatusFailed, putBackReason, decDay(12, 0), decDay(12, 12))}
	_, err := restoreAtTime(t, forkedAt(decDay(12, 2), decDay(12, 10)), restoreHistory{jobs: jobs}, decDay(12, 5))
	if err == nil || !strings.HasSuffix(err.Error(), "choose a time before 2026-12-17T12:02:00Z or after 2026-12-17T12:10:00Z, or restore a backup") {
		t.Fatalf("got %v", err)
	}
	_, err = restoreAtTime(t, forkedAt(decDay(12, 2)), restoreHistory{jobs: []domain.RestoreJob{
		inPlaceJob(domain.RestoreStatusFailed, notPutBackReason, decDay(12, 0), decDay(12, 12))}}, decDay(20, 0))
	if err == nil || !strings.HasSuffix(err.Error(), "choose a time before 2026-12-17T12:02:00Z, or restore a backup") {
		t.Fatalf("got %v", err)
	}
}

func reached(step string, job domain.RestoreJob) domain.RestoreJob {
	job.CurrentStep = step
	return job
}

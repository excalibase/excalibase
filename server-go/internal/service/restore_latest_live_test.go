package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1268: "latest backup" is a backup of the database that stands now. The copies a restore takes, and
// backups of the database it replaced, are restored only when named.

func done(id string, at time.Time) BackupRef {
	return BackupRef{ID: id, Status: backupStatusCompleted, StartedAt: at.UTC().Format(time.RFC3339)}
}

func TestNewestLiveBackupLeavesOutRestoreCopiesAndWhatCameBeforeThem(t *testing.T) {
	nine := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	refs := []BackupRef{done("nightly", nine), done("safety", nine.Add(time.Hour)), done("checked", nine.Add(61*time.Minute))}
	log, err := withRestoreCopy("", "safety", restoreCopyBefore, nine.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if log, err = withRestoreCopy(log, "checked", restoreCopyChecked, nine.Add(61*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, ok := newestLiveBackup(refs, log); !ok || got.ID != "nightly" {
		t.Fatalf("latest %q %v before anything was replaced, want nightly", got.ID, ok)
	}
	if log, err = withReplaced(log, nine.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, ok := newestLiveBackup(refs, log); ok {
		t.Fatalf("latest is %s, a backup from before the restore or a copy it took", got.ID)
	}
	refs = append(refs, done("after", nine.Add(2*time.Hour)))
	if got, ok := newestLiveBackup(refs, log); !ok || got.ID != "after" {
		t.Fatalf("latest %q %v, want after", got.ID, ok)
	}
	if got, _ := newestLiveBackup(refs[:3], ""); got.ID != "checked" {
		t.Fatalf("without a restore the newest is latest, got %s", got.ID)
	}
}

func TestRestoreRecordsTheCopiesItTakes(t *testing.T) {
	w, restorer, _ := rebuiltRestore(t)
	w.probeErrs = []error{errInjectedStop}
	restoreOf(w, restorer)
	row, err := w.instances.FindByProjectID("proj-a")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, copied := range restoreCopies(row.RollbackLog) {
		kinds = append(kinds, copied.kind)
	}
	if !slices.Equal(kinds, []string{restoreCopyBefore, restoreCopyChecked}) {
		t.Fatalf("recorded %v of %d copies", kinds, w.copies)
	}
}

func TestDatabaseARestoreCopiedIsBackedUpAgain(t *testing.T) {
	nine := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	log, _ := withRestoreCopy("", "safety", restoreCopyBefore, nine)
	log, _ = withReplaced(log, nine)
	inst := &domain.DatabaseInstance{ProjectID: "p", RollbackLog: log}
	for name, tc := range map[string]struct {
		refs []BackupRef
		want int
	}{
		"only the copy":     {[]BackupRef{done("safety", nine)}, 1},
		"one since":         {[]BackupRef{done("safety", nine), done("after", nine.Add(time.Minute))}, 0},
		"one running since": {[]BackupRef{{ID: "run", Status: backupStatusInProgress, StartedAt: "2026-10-11T09:01:00Z"}}, 0},
		"a failed one":      {[]BackupRef{{ID: "run", Status: backupStatusFailed, StartedAt: "2026-10-11T09:01:00Z"}}, 1},
	} {
		adapter := &listedBackups{refs: tc.refs}
		if err := backUpSinceRestore(context.Background(), adapter, inst); err != nil || adapter.triggered != tc.want {
			t.Errorf("%s: %d backups (%v), want %d", name, adapter.triggered, err, tc.want)
		}
	}
}

type listedBackups struct {
	BackupAdapter
	refs      []BackupRef
	triggered int
}

func (l *listedBackups) List(context.Context, *domain.DatabaseInstance) ([]BackupRef, error) {
	return l.refs, nil
}

func (l *listedBackups) TriggerManual(context.Context, *domain.DatabaseInstance) (BackupRef, error) {
	l.triggered++
	return BackupRef{}, nil
}

// A restore that replaced nothing leaves the database, and so its earlier backups, as they were: only the copy
// it took is left out. The replaced database's backups are left out once it is gone.
func TestLatestBackupMovesOnlyWhenTheDatabaseWasReplaced(t *testing.T) {
	earlier := done("nightly", time.Now().Add(-time.Hour))
	for name, tc := range map[string]struct {
		replaced []error
		latest   bool
	}{
		"not replaced":                {[]error{ErrDatabaseNotReplaced}, true},
		"replaced":                    {nil, false},
		"replaced, then not put back": {[]error{errInjectedStop, errInjectedStop}, false},
	} {
		w, restorer, _ := rebuiltRestore(t)
		w.replaceErrs = tc.replaced
		restoreOf(w, restorer)
		row, err := w.instances.FindByProjectID("proj-a")
		if err != nil {
			t.Fatal(err)
		}
		refs := []BackupRef{earlier, done("safety-1", time.Now())}
		got, ok := newestLiveBackup(refs, row.RollbackLog)
		if ok != tc.latest || (ok && got.ID != "nightly") {
			t.Errorf("%s: latest %q %v, want the earlier backup %v", name, got.ID, ok, tc.latest)
		}
	}
}

// A backup of the replaced database that was still running when it was replaced finishes afterwards. It is not
// of the database that stands, neither as "latest" nor as cover for it.
func TestABackupStartedBeforeTheReplacementIsNotOfTheDatabaseThatStands(t *testing.T) {
	nine := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	log, _ := withReplaced("", nine)
	running := done("nightly", nine.Add(-10*time.Minute))
	running.FinishedAt = nine.Add(10 * time.Minute).Format(time.RFC3339)
	if got, ok := newestLiveBackup([]BackupRef{running}, log); ok {
		t.Fatalf("latest is %s, taken of the replaced database", got.ID)
	}
	adapter := &listedBackups{refs: []BackupRef{running}}
	err := backUpSinceRestore(context.Background(), adapter, &domain.DatabaseInstance{ProjectID: "p", RollbackLog: log})
	if err != nil || adapter.triggered != 1 {
		t.Fatalf("%d backups started (%v), want 1", adapter.triggered, err)
	}
}

// flakyReplacedRecord refuses the first write that says the database was replaced.
type flakyReplacedRecord struct {
	storage.InstanceStore
	refused bool
}

func (s *flakyReplacedRecord) UpdateIfStatus(inst *domain.DatabaseInstance, status string) error {
	if !s.refused && strings.Contains(inst.RollbackLog, restoreReplaced) {
		s.refused = true
		return errInjectedStop
	}
	return s.InstanceStore.UpdateIfStatus(inst, status)
}

// Unwritten, the replaced database's backups would pass for the latest again.
func TestTheReplacementIsRecordedThroughAFailedWrite(t *testing.T) {
	w, restorer, _ := rebuiltRestore(t)
	flaky := &flakyReplacedRecord{InstanceStore: restorer.instances}
	restorer.instances = flaky
	restorer.after = func(time.Duration) <-chan time.Time {
		tick := make(chan time.Time, 1)
		tick <- time.Time{}
		return tick
	}
	restoreOf(w, restorer)
	row, err := w.instances.FindByProjectID("proj-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, since := sinceRestore(row.RollbackLog); !flaky.refused || since.IsZero() {
		t.Fatalf("refused %v, replacement recorded at %v", flaky.refused, since)
	}
}

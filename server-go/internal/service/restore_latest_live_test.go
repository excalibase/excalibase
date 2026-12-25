package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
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

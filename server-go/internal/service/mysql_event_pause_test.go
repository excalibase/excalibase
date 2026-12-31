package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1404: a deletion and a pause given up for the customer's own event name it, in the answer and on the project.
func TestADeletionNamesTheEventThatStopsItsLastBackup(t *testing.T) {
	backups := &unmakeableBackups{newest: "2026-12-24T03:00:05Z", triggerErr: eventRefused()}
	svc, store := newUnmakeableBackupLab(t, backups)
	_, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	var failed *LastBackupError
	if !errors.As(err, &failed) || !errors.Is(err, ErrPauseBackupNotCompleted) {
		t.Fatalf("err = %v, want the last backup named", err)
	}
	row := requireStatus(t, store, domain.StatusActive)
	if row.FailureReason != failed.Error() || !strings.Contains(failed.Text, "2026-12-24 03:00 UTC") {
		t.Fatalf("says %q / %q", row.FailureReason, failed.Text)
	}
	requireOnlyTheEvent(t, failed.Text)
	requireDeletedWithoutABackup(t, svc, store, backups)
}

func TestAPauseNamesTheEventThatStopsItsBackup(t *testing.T) {
	f := newObservedPause(t)
	f.svc.backups = &unmakeableBackups{triggerErr: eventRefused()}
	err := f.pause(t)
	if !errors.Is(err, ErrPauseBackupNotCompleted) {
		t.Fatalf("err: got %v, want ErrPauseBackupNotCompleted", err)
	}
	requireOnlyTheEvent(t, err.Error())
	if row := f.reload(t); row.Status != string(domain.StatusActive) || row.FailureReason != err.Error() {
		t.Errorf("the project runs on and says why: %s %q", row.Status, row.FailureReason)
	}
}

func requireOnlyTheEvent(t *testing.T, said string) {
	t.Helper()
	if !strings.Contains(said, "shop.tick") || !strings.Contains(said, ". Why: ") || !strings.HasSuffix(said, `then use "Back up now".`) || strings.Contains(said, "10.0.0.9") || strings.Contains(said, "exited") {
		t.Errorf("the customer reads %q", said)
	}
}

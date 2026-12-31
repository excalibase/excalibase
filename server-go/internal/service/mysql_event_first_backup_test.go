package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1404: a restore in place and a copy of now take a backup first. Refused for the customer's own event, they name it.
func eventRefused() error {
	return fmt.Errorf("back up p1 on 10.0.0.9: dump: %w", asEventRefusal(errors.New(
		"exited 1: Two semicolons in a row (;;) stop the backup. They are in the name, comment, definer or text of: shop.tick. Change or drop the scheduled event, then use \"Back up now\".")))
}

func requireNamesTheEvent(t *testing.T, err error) {
	t.Helper()
	said := publicRestoreFailure(err)
	if !strings.Contains(said, "shop.tick") || !strings.Contains(said, "nothing was changed") || strings.Contains(said, "10.0.0.9") || strings.Contains(said, "exited") {
		t.Errorf("the customer reads %q", said)
	}
}

func TestARestoreInPlaceNamesTheEventThatStopsItsFirstBackup(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.backupErr = eventRefused()
	requireNamesTheEvent(t, restorer.Restore(context.Background(), w, "proj-a", restoreAt()))
	row, err := w.instances.FindByProjectID("proj-a")
	if err != nil || row.Status != string(domain.StatusActive) || hasEntry(w.calls, "replace") {
		t.Errorf("the project is back in service, untouched: %+v %v %v", row, w.calls, err)
	}
	w.backupErr = nil
	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err != nil {
		t.Errorf("the event is dropped, the restore works: %v", err)
	}
}

func TestACopyOfNowNamesTheEventThatStopsItsBackup(t *testing.T) {
	adapter := &copyAdapter{configured: true, backupErr: eventRefused()}
	svc, _ := copyService(t, adapter, nil)
	err := svc.RestoreSubmittedCopy(context.Background(), "src", copyNow())
	requireNamesTheEvent(t, err)
	if !errors.Is(err, ErrCopyBackupFailed) || len(adapter.restored) != 0 {
		t.Errorf("no copy is made: %v %v", err, adapter.restored)
	}
}

// The customer of a stopped project cannot reach the event: staff are told, as for any other database that cannot be copied.
func TestAStoppedProjectWithSuchAnEventStillTellsStaff(t *testing.T) {
	w, restorer := newInPlaceWorld(t, stoppedProject())
	told := &alerts{}
	restorer.alerter = told
	w.backupErr = eventRefused()
	err := restorer.Restore(context.Background(), &identified{inPlaceWorld: w, reads: []identityRead{original}}, "proj-a", restoreAt())
	if said := publicRestoreFailure(err); !strings.HasPrefix(said, RestoreUncopied) || len(told.uncopiable) != 1 || restoreSteps(w, "replace") != 0 {
		t.Errorf("answer %q, staff told %d times", said, len(told.uncopiable))
	}
}

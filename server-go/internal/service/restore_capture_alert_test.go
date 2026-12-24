package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A capture that stays down is tried on every pass and reaches staff after a few
// minutes; the alert closes itself once it runs (EXC-1271).
func TestCaptureLeftDownReachesStaffAfterAFewMinutesAndTheAlertClosesItself(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.failOnce = map[string]error{"restart-replication": errInjectedStop}
	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err != nil {
		t.Fatalf("Restore = %v", err)
	}
	store, mails := NewAlertingService(t.TempDir()), &mailCountingNotifier{}
	recovery := recoveryOf(w, nil)
	recovery.SetRestoreAlerter(NewRetryEscalator(store, mails, 1))
	broken := true
	recovery.SetRestoreCaptureRestarter(failingWhile(&broken))
	pass := func() { recovery.RecoverInterruptedInPlaceRestores(context.Background()) }

	pass()
	if open := openPlatformAlerts(t, store); len(open) != 0 {
		t.Fatalf("alert at once: %v", open)
	}
	ageCaptureRecord(t, w, captureAlertAfter)
	pass()
	pass()
	if open := openPlatformAlerts(t, store); !open[captureDownPrefix+"proj-a"] || mails.raised != 1 {
		t.Fatalf("after %s: open %v, mails %d", captureAlertAfter, open, mails.raised)
	}

	broken = false
	pass()
	if open := openPlatformAlerts(t, store); len(open) != 0 || mails.cleared != 1 {
		t.Fatalf("after it runs: open %v, resolved mails %d", open, mails.cleared)
	}
}

func failingWhile(broken *bool) func(context.Context, *domain.DatabaseInstance) error {
	return func(context.Context, *domain.DatabaseInstance) error {
		if *broken {
			return errInjectedStop
		}
		return nil
	}
}

func ageCaptureRecord(t *testing.T, w *inPlaceWorld, by time.Duration) {
	t.Helper()
	row := stopRowOf(t, w).Clone()
	records := parseRollbackLog(row.RollbackLog)
	for i := range records {
		if isCaptureDown(records[i]) {
			since, err := time.Parse(time.RFC3339, records[i].ForFailure)
			if err != nil {
				t.Fatalf("record %q: %v", row.RollbackLog, err)
			}
			records[i].ForFailure = since.Add(-by).Format(time.RFC3339)
		}
	}
	log, err := encodeRecords(records)
	if err != nil || !strings.Contains(log, captureDown) {
		t.Fatalf("no record of the capture: %q %v", log, err)
	}
	row.RollbackLog = log
	if err := w.instances.Update(row); err != nil {
		t.Fatal(err)
	}
}

package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// EXC-1404: the event that stops a MySQL backup is named to the customer, and nothing around it is.
func TestTheEventThatStopsAMySQLBackupIsNamedToTheCustomer(t *testing.T) {
	refusal := &service.MySQLEventRefusal{}
	if text, ok := publicText(fmt.Errorf("back up p1 on 10.0.0.9: %w", refusal)); !ok || text != refusal.Error() {
		t.Fatalf("the refusal's own sentence and only that: %q %v", text, ok)
	}
	for err, want := range map[error]int{fmt.Errorf("dump: %w", refusal): http.StatusConflict, errors.New("exited 1"): http.StatusInternalServerError} {
		w := httptest.NewRecorder()
		writeBackupFailure(w, err)
		if w.Code != want {
			t.Fatalf("%v answers %d, want %d", err, w.Code, want)
		}
	}
}

// A deletion and a pause given up for the event: the project's stored reason and the pause's answer reach the customer, a cause around them does not.
func TestTheEventThatStopsADeletionOrAPauseIsShown(t *testing.T) {
	const why = " Why: Two semicolons in a row (;;) stop the backup. They are in the name, comment, definer or text of: shop.tick. Change or drop the scheduled event, then use \"Back up now\"."
	paused := service.ErrPauseBackupNotCompleted.Error() + "." + why
	for _, said := range []string{paused, service.LastBackupSentences()[0] + why, fmt.Sprintf(service.LastBackupOldFormat, "2026-12-24 03:00 UTC") + why} {
		if publicFailureMessage(said) != said {
			t.Errorf("withheld from the customer: %q", said)
		}
		if publicFailureMessage(said+" pod x-0 failed") != "" || publicFailureMessage("pod x-0 failed"+why) != "" {
			t.Errorf("a cause added to it is shown: %q", said)
		}
	}
	if got := lifecycleMessage(errors.New(paused)); got != paused {
		t.Errorf("the pause answers %q", got)
	}
}

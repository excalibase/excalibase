package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// EXC-1260: a last backup that could not be made is the customer's to decide on, not a server fault.
func TestAFailedLastBackupIsNotAServerError(t *testing.T) {
	said := fmt.Sprintf(service.LastBackupOldFormat, "2026-12-24 03:00 UTC")
	w := httptest.NewRecorder()

	writeDeprovisionError(w, fmt.Errorf("%w: %w", service.ErrDeletionStopFailed, &service.LastBackupError{Text: said}))

	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Your newest backup is from 2026-12-24 03:00 UTC.") ||
		!strings.Contains(w.Body.String(), `"code":"LAST_BACKUP_FAILED"`) {
		t.Fatalf("answer = %d %s", w.Code, w.Body.String())
	}
}

func TestACustomerReadsTheLastBackupSentences(t *testing.T) {
	sentences := append(service.LastBackupSentences(), service.DeletionWaitsForBackup, fmt.Sprintf(service.LastBackupOldFormat, "2026-12-24 03:00 UTC"),
		fmt.Sprintf(service.KeptOldFormat, "2026-12-24 03:00 UTC"))
	for _, sentence := range sentences {
		if publicFailureMessage(sentence) != sentence {
			t.Errorf("withheld from the customer: %q", sentence)
		}
		if publicFailureMessage(sentence+" pod x-0 failed") != "" {
			t.Errorf("a cause added to it is shown: %q", sentence)
		}
	}
}

func TestDeleteWithoutALastBackupIsRead(t *testing.T) {
	r := httptest.NewRequest(http.MethodDelete, "/", strings.NewReader(`{"withoutLastBackup":true}`))
	opts, err := decodeDeprovisionOptions(r)
	if err != nil || !opts.WithoutLastBackup || opts.DeleteBackups != nil {
		t.Fatalf("opts = %+v err %v", opts, err)
	}
}

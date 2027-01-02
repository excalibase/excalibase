package handler

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func TestADeleteRefusalCarriesNoInnerWords(t *testing.T) {
	apps := &storage.DatabaseHoldsAppsError{ProjectID: "proj-b", HeldBy: "proj-a"}
	for name, err := range map[string]error{
		"apps": apps, "wrapped apps": fmt.Errorf("%w: persist PAUSING state for proj-b: %w", service.ErrDeletionStopFailed, apps),
		"replicas":  fmt.Errorf("persist PAUSING state for proj-b: %w", service.ErrSourceHasReplicas),
		"protected": fmt.Errorf("persist PAUSING state for proj-b: %w", service.ErrDeletionProtected),
		"changed":   fmt.Errorf("persist PAUSING state for proj-b: %w", storage.ErrProjectStatusChanged),
		"busy":      fmt.Errorf("persist PAUSING state for proj-b: %w", service.ErrProjectOperationRunning),
	} {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			w := httptest.NewRecorder()
			writeDeprovisionError(w, err)
			if b := w.Body.String(); strings.Contains(b, "PAUSING") || strings.Contains(b, "proj-") || w.Code >= 500 {
				t.Fatalf("%d %s", w.Code, b)
			}
		})
	}
}

// The errors as the store and the service really word them: with the id, and the status found.
func TestADeleteRefusalSaysWhatToDoWithoutIds(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"protected": {fmt.Errorf("%w for proj-b", service.ErrDeletionProtected), "turn it off first"},
		"changed":   {fmt.Errorf("persist PAUSING state for proj-b: %w", fmt.Errorf("%w: proj-b is PAUSED, expected ACTIVE", storage.ErrProjectStatusChanged)), "reload and try again"},
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			writeDeprovisionError(w, tc.err)
			if b := w.Body.String(); !strings.Contains(b, tc.want) || strings.Contains(b, "proj-") || strings.Contains(b, "PAUS") || w.Code >= 500 {
				t.Fatalf("%d %s", w.Code, b)
			}
		})
	}
}

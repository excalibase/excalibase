package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestACancelWhileTheProjectIsHeldSaysToTryAgain(t *testing.T) {
	h := newGraceHarness(t)
	if _, err := h.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	release := heldByAPause(t, h.svc.claimer())
	err := h.svc.CancelDeletion(context.Background(), graceProject)
	if !errors.Is(err, ErrProjectOperationRunning) || !strings.Contains(err.Error(), "again in a few minutes") {
		t.Errorf("told %v", err)
	}
	release()
	if err := h.svc.CancelDeletion(context.Background(), graceProject); err != nil || h.row(t).Status != string(domain.StatusPaused) {
		t.Errorf("once free: %v", err)
	}
}

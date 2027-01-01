package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func heldByAPause(t *testing.T, claimer ProjectOperationClaimer) func() {
	t.Helper()
	release, claimed, err := claimer.Claim(context.Background(), graceProject, OperationPause)
	if err != nil || !claimed {
		t.Fatalf("hold: %t %v", claimed, err)
	}
	return release
}

func TestProtectionOffWaitsForTheProjectToo(t *testing.T) {
	h := newGraceHarness(t)
	if err := h.svc.SetDeletionProtection(graceProject, true); err != nil {
		t.Fatal(err)
	}
	release := heldByAPause(t, h.svc.claimer())
	if err := h.svc.SetDeletionProtection(graceProject, false); !errors.Is(err, ErrProjectOperationRunning) {
		t.Errorf("beside a holder: %v", err)
	}
	if !isProtected(h.row(t)) {
		t.Error("switched off beside the holder")
	}
	release()
	if err := h.svc.SetDeletionProtection(graceProject, false); err != nil || isProtected(h.row(t)) {
		t.Errorf("once free: %v", err)
	}
}

func TestABusyProjectSaysWhatItIsDoing(t *testing.T) {
	for status, want := range map[domain.ProvisioningStage]string{
		domain.StatusPausing:   "This project is being paused. Try again when it is done",
		domain.StatusUpgrading: "This project is being upgraded. Try again when it is done",
		"ACTIVE":               "another operation on this project is running",
	} {
		t.Run(string(status), func(t *testing.T) {
			h := newGraceHarness(t)
			row := h.row(t)
			row.Status = string(status)
			if err := h.store.Update(row); err != nil {
				t.Fatal(err)
			}
			defer heldByAPause(t, h.svc.claimer())()
			_, release, err := h.svc.holdProject(context.Background(), graceProject, OperationDeletionProtection, anyStatus)
			if release != nil || !errors.Is(err, ErrProjectOperationRunning) || !errors.Is(err, storage.ErrProjectBusy) || !strings.Contains(err.Error(), want) {
				t.Errorf("told %v, want %q", err, want)
			}
		})
	}
}

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// beforeTheWrite is the project store that runs do once, just before the deletion is written.
type beforeTheWrite struct {
	*storage.FileSystemStore
	do func()
}

func (s *beforeTheWrite) BeginDeletion(projectID string, deleteBackups *bool) (bool, error) {
	if do := s.do; do != nil {
		s.do = nil
		do()
	}
	return s.FileSystemStore.BeginDeletion(projectID, deleteBackups)
}

// protectBeforeTheWrite turns the protection on when the delete has looked and not written yet.
func protectBeforeTheWrite(t *testing.T, h *graceHarness) {
	t.Helper()
	files, ok := h.store.(*storage.FileSystemStore)
	if !ok {
		t.Fatal("the test's project store has changed")
	}
	h.svc.store = &beforeTheWrite{FileSystemStore: files, do: func() {
		row, on := h.row(t), true
		row.DeletionProtection = &on
		if err := h.store.Update(row); err != nil {
			t.Fatal(err)
		}
	}}
}

// The protection is on when its click says so, and then no delete goes through, whatever it read before.
func TestProtectionTurnedOnWhileADeleteIsUnderWayIsKept(t *testing.T) {
	for name, del := range map[string]func(*graceHarness) error{
		"delete now": func(h *graceHarness) error {
			return h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{})
		},
		"staff's drop": func(h *graceHarness) error {
			return h.svc.DeprovisionWithOptions(context.Background(), graceProject, DeprovisionOptions{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, stopper := newStoppingGrace(t)
			protectBeforeTheWrite(t, h)

			err := del(h)
			row := h.row(t)
			if !errors.Is(err, ErrDeletionProtected) || row == nil || row.Status != string(domain.StatusActive) || !isProtected(row) {
				t.Fatalf("%v, row %+v; want it refused, running and protected", err, row)
			}
			if len(stopper.stops) != 0 || len(h.deleter.remaining()) != 1 {
				t.Fatalf("stops %v, backups %v; a refused delete changes nothing", stopper.stops, h.deleter.remaining())
			}
		})
	}
}

// A deletion that has begun is never answered with "protected": the click is refused and says what to do.
func TestProtectingAProjectWhoseDeletionBeganIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		begun func(*testing.T, *graceHarness, *domain.DatabaseInstance)
		want  error
	}{
		"being deleted": {func(t *testing.T, h *graceHarness, row *domain.DatabaseInstance) {
			if _, err := h.store.BeginDeletion(row.ProjectID, nil); err != nil {
				t.Fatal(err)
			}
		}, storage.ErrProjectDeleting},
		"scheduled for later": {func(t *testing.T, h *graceHarness, row *domain.DatabaseInstance) {
			if _, err := h.svc.ScheduleDeletion(context.Background(), row.ProjectID, DeprovisionOptions{}); err != nil {
				t.Fatal(err)
			}
		}, ErrScheduledForDeletion},
		"being stopped for it": {stopsForDeletion(domain.StatusPausing), ErrScheduledForDeletion},
		"stopped for it":       {stopsForDeletion(domain.StatusPaused), ErrScheduledForDeletion},
	} {
		t.Run(name, func(t *testing.T) {
			h := newGraceHarness(t)
			c.begun(t, h, h.row(t))

			err := h.svc.SetDeletionProtection(graceProject, true)
			if !errors.Is(err, c.want) || isProtected(h.row(t)) {
				t.Fatalf("%v, protected %t; want it refused with %v", err, isProtected(h.row(t)), c.want)
			}
		})
	}
}

func stopsForDeletion(status domain.ProvisioningStage) func(*testing.T, *graceHarness, *domain.DatabaseInstance) {
	return func(t *testing.T, h *graceHarness, row *domain.DatabaseInstance) {
		at := h.now
		row.Status, row.PauseReason, row.DeletionScheduledAt = string(status), PauseReasonDeletion, &at
		if err := h.store.Update(row); err != nil {
			t.Fatal(err)
		}
	}
}

// A delete taken back leaves the project protected, and protection can be switched again.
func TestProtectionAfterADeleteTakenBack(t *testing.T) {
	h := newGraceHarness(t)
	if _, err := h.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.CancelDeletion(context.Background(), graceProject); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{false, true} {
		if err := h.svc.SetDeletionProtection(graceProject, on); err != nil || isProtected(h.row(t)) != on {
			t.Fatalf("switch to %t: %v", on, err)
		}
	}
}

// An operation that read the row before would write the old answer back over the protection, so the click waits for it.
func TestProtectingWaitsForTheOperationThatHoldsTheProject(t *testing.T) {
	h := newGraceHarness(t)
	release, err := h.svc.holdLifecycle(context.Background(), graceProject)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.SetDeletionProtection(graceProject, true); !errors.Is(err, ErrProjectOperationRunning) || isProtected(h.row(t)) {
		t.Fatalf("while another operation runs: %v, protected %t", err, isProtected(h.row(t)))
	}
	release()
	for range 2 { // the lease is given back each time
		if err := h.svc.SetDeletionProtection(graceProject, true); err != nil || !isProtected(h.row(t)) {
			t.Fatalf("once it ended: %v", err)
		}
	}
}

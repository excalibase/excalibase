package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// During an update a newer server has put the delete on the queue, and the "take it back" click lands on a server that does
// not delete by the queue itself. Its answer may be "busy", but never "taken back" while the job stays open.
func TestADeleteOnTheQueueIsNotTakenBackBesideItsJob(t *testing.T) {
	ctx := context.Background()
	h := newGraceHarness(t)
	if _, err := h.svc.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	h.svc.deletionClaimer = openJobs(false, true, nil) // the job is open
	err := h.svc.CancelDeletion(ctx, graceProject)
	if !errors.Is(err, ErrProjectOperationRunning) || h.row(t).Status != string(domain.StatusPendingDeletion) {
		t.Errorf("beside its open job: %v, status %s", err, h.row(t).Status)
	}
}

// Every click that changes a scheduled delete: beside its job it is busy and changes
// nothing, with our database older it is refused, and when the job has gone it works.
func TestAScheduledDeleteIsNotChangedBesideItsJob(t *testing.T) {
	ctx, drop := context.Background(), true
	for name, click := range map[string]func(s *ProvisioningService) error{
		"taken back":                func(s *ProvisioningService) error { return s.CancelDeletion(ctx, graceProject) },
		"taken back by the account": func(s *ProvisioningService) error { return s.CancelAccountsDeletion(ctx, graceProject) },
		"taken back by staff":       func(s *ProvisioningService) error { return s.CancelAccountsDeletionUnprotected(ctx, graceProject) },
		"the backups too": func(s *ProvisioningService) error {
			_, err := s.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{DeleteBackups: &drop})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newGraceHarness(t)
			if _, err := h.svc.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{}); err != nil {
				t.Fatal(err)
			}
			h.svc.backupPurger = newTestPurger(newFakeObjectDeleter())
			h.svc.deletionClaimer = openJobs(false, true, nil)
			h.unchanged(t, ErrProjectOperationRunning, click(h.svc))
			h.unchanged(t, ErrProjectOperationRunning, click(h.svc)) // the first refusal gave the lease back, or this is busy for another reason
			h.svc.deletionClaimer = openJobs(true, false, nil)
			h.unchanged(t, ErrPlatformDatabaseOlder, click(h.svc))
			h.svc.deletionClaimer = openJobs(false, false, nil)
			if err := click(h.svc); err != nil {
				t.Errorf("without a job: %v", err)
			}
			if row := h.row(t); row.Status == string(domain.StatusPendingDeletion) && !row.DeletionDeleteBackups {
				t.Error("without a job the click changed nothing")
			}
		})
	}
}

// unchanged: the click got this error, and the delete stands as it was asked.
func (h *graceHarness) unchanged(t *testing.T, want, err error) {
	t.Helper()
	if row := h.row(t); !errors.Is(err, want) || row.Status != string(domain.StatusPendingDeletion) || row.DeletionDeleteBackups || row.DeletionDueAt == nil {
		t.Errorf("%v, want %v; status %s, backups go too: %v", err, want, row.Status, row.DeletionDeleteBackups)
	}
}

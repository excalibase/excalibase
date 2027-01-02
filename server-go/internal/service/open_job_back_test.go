package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Every click that changes a scheduled delete, on a server that has only the core. Taking it back goes past the job, which then does
// nothing more (TestTheRealTakeBackBesideAJob); another choice for the backups is busy and changes nothing. With our database older
// both are refused.
func TestAScheduledDeleteIsNotChangedBesideItsJob(t *testing.T) {
	ctx, drop := context.Background(), true
	for name, c := range map[string]struct {
		click func(s *ProvisioningService) error
		busy  bool
	}{
		"taken back":                {click: func(s *ProvisioningService) error { return s.CancelDeletion(ctx, graceProject) }},
		"taken back by the account": {click: func(s *ProvisioningService) error { return s.CancelAccountsDeletion(ctx, graceProject) }},
		"taken back by staff":       {click: func(s *ProvisioningService) error { return s.CancelAccountsDeletionUnprotected(ctx, graceProject) }},
		"the backups too": {busy: true, click: func(s *ProvisioningService) error {
			_, err := s.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{DeleteBackups: &drop})
			return err
		}},
	} {
		for _, job := range []bool{true, false} {
			t.Run(fmt.Sprint(name, ", a job ", job), func(t *testing.T) { scheduledDeleteBesideItsJob(t, c.click, c.busy, job) })
		}
	}
}

// scheduledDeleteBesideItsJob: a click on a scheduled delete, with or without a job on the queue, refused while our database is
// older, and then changed or refused as busy.
func scheduledDeleteBesideItsJob(t *testing.T, click func(s *ProvisioningService) error, busy, job bool) {
	h := newGraceHarness(t)
	if _, err := h.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	h.svc.backupPurger = newTestPurger(newFakeObjectDeleter())
	h.svc.deletionClaimer = openJobs(true, job, nil)
	h.unchanged(t, ErrPlatformDatabaseOlder, click(h.svc))
	h.svc.deletionClaimer = openJobs(false, job, nil)
	if job && busy {
		h.unchanged(t, ErrProjectOperationRunning, click(h.svc))
		h.unchanged(t, ErrProjectOperationRunning, click(h.svc)) // the first refusal gave the lease back, or this is busy for another reason
		return
	}
	if err := click(h.svc); err != nil {
		t.Error(err)
	}
	if row := h.row(t); row.Status == string(domain.StatusPendingDeletion) && !row.DeletionDeleteBackups {
		t.Error("the click changed nothing")
	}
}

// The whole of today's sweep on a server without the kind: a delete staff hold stays, let go it is done.
func TestTodaysSweepAndAHeldDelete(t *testing.T) {
	h := newGraceHarness(t)
	if _, err := h.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	held, c := true, openJobs(false, true, nil)
	c.RefusesDelete = func(context.Context, string) (bool, error) { return held, nil }
	h.svc.deletionClaimer = c
	h.now = h.now.Add(DeletionGracePeriod + time.Minute)
	if report := h.svc.RunDueDeletions(context.Background()); h.row(t) == nil || len(report.Failed) != 0 {
		t.Errorf("held, and %+v", report)
	}
	held = false
	if h.svc.RunDueDeletions(context.Background()); h.row(t) != nil {
		t.Error("let go, and not deleted")
	}
}

// Every way to delete a running project, refused: our database is older, nobody can say, staff hold its job. Nothing was stopped,
// neither the database nor the apps, and nothing is noted. Asked again when the reason is gone, it goes through.
func TestARefusedDeleteChangesNothing(t *testing.T) {
	ctx := context.Background()
	for name, ask := range map[string]func(s *ProvisioningService) error{
		"delete": func(s *ProvisioningService) error {
			_, err := s.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{})
			return err
		},
		"delete in the background": func(s *ProvisioningService) error {
			_, err := s.ScheduleDeletionInBackground(ctx, graceProject, DeprovisionOptions{})
			return err
		},
		"delete now": func(s *ProvisioningService) error { return s.DeleteNow(ctx, graceProject, DeprovisionOptions{}) },
	} {
		for why, c := range map[string]refusal{
			"older":     {older: true, want: ErrPlatformDatabaseOlder},
			"not known": {silent: errors.New("the cluster does not answer"), want: ErrOlderNotKnown},
			"held":      {held: true, want: ErrProjectOperationRunning},
		} {
			for _, bare := range []bool{false, true} {
				refusedDeleteChangesNothing(t, fmt.Sprintf("%s, %s, no database %v", name, why, bare), ask, bare, c)
			}
		}
	}
}

// refusal is why a delete is refused: our database is older, nobody can say, or staff hold its job.
type refusal struct {
	older, held bool
	silent      error
	want        error
}

// refusedDeleteChangesNothing: one way to delete, refused for one reason, stops nothing and notes nothing; asked again when
// the reason is gone, it goes through.
func refusedDeleteChangesNothing(t *testing.T, what string, ask func(s *ProvisioningService) error, bare bool, c refusal) {
	h := newGraceHarness(t)
	stopper := &recordingStopper{pauser: h.pauser}
	h.svc.SetProjectWorkloadStopper(stopper)
	if row := h.row(t); bare {
		row.NoDatabase = true
		if err := h.store.Update(row); err != nil {
			t.Fatal(err)
		}
	}
	claimer := openJobs(false, false, nil)
	claimer.Older = func(context.Context) (bool, error) { return c.older, c.silent }
	claimer.RefusesDelete = func(context.Context, string) (bool, error) { return c.held, nil }
	h.svc.deletionClaimer = claimer
	err := ask(h.svc)
	row := h.row(t)
	if row == nil || !errors.Is(err, c.want) || row.Status != "ACTIVE" || row.DeletionScheduledAt != nil || len(h.pauser.calls)+len(stopper.stops) != 0 {
		t.Errorf("%s: %v; %+v; stopped %v %v", what, err, row, h.pauser.calls, stopper.stops)
		return
	}
	h.svc.deletionClaimer = openJobs(false, false, nil)
	if err := ask(h.svc); err != nil {
		t.Errorf("%s, asked again: %v", what, err)
	}
}

// unchanged: the click got this error, and the delete stands as it was asked.
func (h *graceHarness) unchanged(t *testing.T, want, err error) {
	t.Helper()
	if row := h.row(t); !errors.Is(err, want) || row.Status != string(domain.StatusPendingDeletion) || row.DeletionDeleteBackups || row.DeletionDueAt == nil {
		t.Errorf("%v, want %v; status %s, backups go too: %v", err, want, row.Status, row.DeletionDeleteBackups)
	}
}

package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// fakeDue records the due-work calls a schedule change makes.
type fakeDue struct {
	storage.DueWorkStore
	mu        sync.Mutex
	events    []string
	seedDue   time.Time
	armErr    error
	deleteErr error
}

func (f *fakeDue) DeleteDueWork(_ context.Context, kind, project string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "delete "+kind+" "+project)
	return f.deleteErr
}

func (f *fakeDue) ArmDueWork(_ context.Context, kind, project string, due, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "arm "+kind+" "+project)
	f.seedDue = due
	if f.armErr != nil {
		return f.armErr
	}
	return nil
}

func dueScheduler(due *fakeDue) *BackupScheduler {
	return dueSchedulerRequired(due, false)
}

func dueSchedulerRequired(due *fakeDue, required bool) *BackupScheduler {
	return NewBackupScheduler(BackupSchedulerConfig{
		Schedules: &fakeScheduleStore{}, Lock: &fakeLeaderLock{}, Due: due, DueRequired: required,
		Now: func() time.Time { return time.Date(2026, 12, 3, 10, 7, 0, 0, time.UTC) },
	})
}

func TestRegisteringAScheduleRearmsItsDueRowAtTheNextFire(t *testing.T) {
	due := &fakeDue{}
	s := dueScheduler(due)
	if err := s.Register(context.Background(), &domain.BackupSchedule{ProjectID: "p", Cron: "30 * * * *", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	want := []string{"arm backup p"}
	if len(due.events) != 1 || due.events[0] != want[0] {
		t.Fatalf("events %v, want %v", due.events, want)
	}
	if next := time.Date(2026, 12, 3, 10, 30, 0, 0, time.UTC); !due.seedDue.Equal(next) {
		t.Fatalf("seeded due %v, want %v", due.seedDue, next)
	}
}

func TestADisabledOrRemovedScheduleLeavesNoDueRow(t *testing.T) {
	due := &fakeDue{}
	s := dueScheduler(due)
	if err := s.Register(context.Background(), &domain.BackupSchedule{ProjectID: "p", Cron: "30 * * * *", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if err := s.Unregister(context.Background(), "p"); err != nil {
		t.Fatal(err)
	}
	for _, e := range due.events {
		if e[:3] == "arm" {
			t.Fatalf("events %v: a row was created for a schedule that does not run", due.events)
		}
	}
	if len(due.events) != 2 {
		t.Fatalf("events %v, want a delete for each call", due.events)
	}
}

// With the legacy cron still running, the due-work table is a copy being kept
// warm: its failure must not fail a schedule that was saved and is running.
func TestAFailedDueWriteDoesNotFailASaveWhileTheLegacyCronRuns(t *testing.T) {
	due := &fakeDue{armErr: errors.New("platform db down")}
	if err := dueSchedulerRequired(due, false).Register(context.Background(), &domain.BackupSchedule{ProjectID: "p", Cron: "30 * * * *", Enabled: true}); err != nil {
		t.Fatalf("legacy path failed on the due-work copy: %v", err)
	}
}

// Once the dispatcher owns backups, an unarmed row means the schedule never fires.
func TestAFailedDueWriteFailsASaveOnceTheDispatcherOwnsBackups(t *testing.T) {
	due := &fakeDue{armErr: errors.New("platform db down")}
	if err := dueSchedulerRequired(due, true).Register(context.Background(), &domain.BackupSchedule{ProjectID: "p", Cron: "30 * * * *", Enabled: true}); err == nil {
		t.Fatal("the schedule was reported saved with no row to fire it")
	}
}

// The schedule is already deleted when the due row is dropped. With the legacy
// cron owning backups, a due-table error must not leave that cron firing it.
func TestAFailedDueDeleteStillRemovesTheLiveCronEntryWhileTheLegacyCronRuns(t *testing.T) {
	due := &fakeDue{}
	s := dueScheduler(due)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if err := s.Register(context.Background(), &domain.BackupSchedule{ProjectID: "p", Cron: "30 * * * *", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	due.deleteErr = errors.New("platform db down")
	if err := s.Unregister(context.Background(), "p"); err != nil {
		t.Fatalf("legacy path failed on the due-work copy: %v", err)
	}
	if s.JobCount() != 0 {
		t.Fatal("the deleted schedule's cron entry kept firing")
	}
}

func TestAFailedDueDeleteFailsTheUnregisterOnceTheDispatcherOwnsBackups(t *testing.T) {
	due := &fakeDue{deleteErr: errors.New("platform db down")}
	if err := dueSchedulerRequired(due, true).Unregister(context.Background(), "p"); err == nil {
		t.Fatal("the schedule was reported removed while its due row stays armed")
	}
}

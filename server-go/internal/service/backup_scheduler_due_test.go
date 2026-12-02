package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// fakeDue records the due-work calls a schedule change makes.
type fakeDue struct {
	storage.DueWorkStore
	mu      sync.Mutex
	events  []string
	seedDue time.Time
}

func (f *fakeDue) DeleteDueWork(_ context.Context, kind, project string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "delete "+kind+" "+project)
	return nil
}

func (f *fakeDue) SeedDueWork(_ context.Context, kind, project string, due, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "seed "+kind+" "+project)
	f.seedDue = due
	return nil
}

func dueScheduler(due *fakeDue) *BackupScheduler {
	return NewBackupScheduler(BackupSchedulerConfig{
		Schedules: &fakeScheduleStore{}, Lock: &fakeLeaderLock{}, Due: due,
		Now: func() time.Time { return time.Date(2026, 12, 3, 10, 7, 0, 0, time.UTC) },
	})
}

func TestRegisteringAScheduleRearmsItsDueRowAtTheNextFire(t *testing.T) {
	due := &fakeDue{}
	s := dueScheduler(due)
	if err := s.Register(context.Background(), &domain.BackupSchedule{ProjectID: "p", Cron: "30 * * * *", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	want := []string{"delete backup p", "seed backup p"}
	if len(due.events) != 2 || due.events[0] != want[0] || due.events[1] != want[1] {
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
		if e[:4] == "seed" {
			t.Fatalf("events %v: a row was created for a schedule that does not run", due.events)
		}
	}
	if len(due.events) != 2 {
		t.Fatalf("events %v, want a delete for each call", due.events)
	}
}

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const everyHourSpec = "0 * * * *"

// twoReplicas builds two schedulers over one schedule table, the way two
// control-plane replicas share the platform database.
func twoReplicas(t *testing.T) (leader, other *BackupScheduler, table *fakeScheduleStore) {
	t.Helper()
	leader, table, _, _, _ = setupScheduler(t)
	other = NewBackupScheduler(BackupSchedulerConfig{Schedules: table, Backups: leader.backups, Lock: &fakeLeaderLock{refuse: true}})
	for _, s := range []*BackupScheduler{leader, other} {
		s.checkSchedule = func(string) error { return nil }
		if err := s.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Stop)
	}
	return leader, other, table
}

// A schedule saved on the replica that does not lead is the leader's to fire.
func TestSchedulerReconcile_PicksUpAScheduleSavedThroughAnotherReplica(t *testing.T) {
	leader, other, _ := twoReplicas(t)
	if err := other.Register(context.Background(), &domain.BackupSchedule{ProjectID: "p1", Cron: everyHourSpec, RetentionDays: 7, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if leader.JobCount() != 0 {
		t.Fatal("setup: the leader already knew the schedule")
	}
	if err := leader.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if leader.JobCount() != 1 {
		t.Fatalf("leader has %d jobs after reconcile, want the other replica's schedule", leader.JobCount())
	}
}

// A schedule deleted through another replica must stop firing here.
func TestSchedulerReconcile_DropsAScheduleDeletedThroughAnotherReplica(t *testing.T) {
	leader, other, _ := twoReplicas(t)
	ctx := context.Background()
	if err := leader.Register(ctx, &domain.BackupSchedule{ProjectID: "p1", Cron: everyHourSpec, RetentionDays: 7, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := other.Unregister(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if err := leader.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if leader.JobCount() != 0 {
		t.Fatalf("leader still has %d jobs for a deleted schedule", leader.JobCount())
	}
}

func TestSchedulerReconcile_RebindsAScheduleWhoseCronChanged(t *testing.T) {
	leader, other, _ := twoReplicas(t)
	ctx := context.Background()
	if err := leader.Register(ctx, &domain.BackupSchedule{ProjectID: "p1", Cron: everyHourSpec, RetentionDays: 7, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := other.Register(ctx, &domain.BackupSchedule{ProjectID: "p1", Cron: "30 * * * *", RetentionDays: 7, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := leader.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := leader.JobSpec("p1"); got != "30 * * * *" {
		t.Fatalf("leader fires on %q, want the new cron", got)
	}
	if leader.JobCount() != 1 {
		t.Fatalf("%d jobs, want the old one replaced", leader.JobCount())
	}
}

func TestSchedulerReconcile_DropsAScheduleThatWasDisabled(t *testing.T) {
	leader, other, _ := twoReplicas(t)
	ctx := context.Background()
	if err := leader.Register(ctx, &domain.BackupSchedule{ProjectID: "p1", Cron: everyHourSpec, RetentionDays: 7, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := other.Register(ctx, &domain.BackupSchedule{ProjectID: "p1", Cron: everyHourSpec, RetentionDays: 7, Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if err := leader.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if leader.JobCount() != 0 {
		t.Fatal("a disabled schedule still fires")
	}
}

// With the table unreadable, what is scheduled stays scheduled.
func TestSchedulerReconcile_KeepsTheJobsWhenTheTableCannotBeRead(t *testing.T) {
	leader, _, table := twoReplicas(t)
	ctx := context.Background()
	if err := leader.Register(ctx, &domain.BackupSchedule{ProjectID: "p1", Cron: everyHourSpec, RetentionDays: 7, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	table.listErr = errors.New("platform database down")
	if err := leader.Reconcile(ctx); err == nil {
		t.Fatal("an unreadable table was reported as success")
	}
	if leader.JobCount() != 1 {
		t.Fatal("a failed read dropped the schedules")
	}
}

// A replica that takes over leadership already holds every schedule, with no
// restart: the periodic reconcile keeps all replicas current.
func TestSchedulerReconcile_RunsPeriodicallyUntilStopped(t *testing.T) {
	table := &fakeScheduleStore{}
	standby, _, _, _, _ := setupScheduler(t)
	standby.store = table
	standby.checkSchedule = func(string) error { return nil }
	standby.reconcileEvery = 5 * time.Millisecond
	if err := standby.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := table.UpsertSchedule(context.Background(), &domain.BackupSchedule{ProjectID: "p1", Cron: everyHourSpec, RetentionDays: 7, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for standby.JobCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if standby.JobCount() != 1 {
		standby.Stop()
		t.Fatal("the periodic reconcile never picked up the schedule")
	}
	standby.Stop()
	if standby.JobCount() != 0 {
		t.Fatal("Stop left jobs behind")
	}
}

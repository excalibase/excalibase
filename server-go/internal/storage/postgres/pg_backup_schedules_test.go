//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestBackupSchedules_RoundTrip(t *testing.T) {
	store := testStore(t)
	ss := NewBackupSchedules(store)
	ctx := context.Background()

	if err := ss.UpsertSchedule(ctx, &domain.BackupSchedule{
		ProjectID: "p1", Cron: "0 0 * * *", RetentionDays: 7, Enabled: true,
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	got, err := ss.ListEnabledSchedules(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 || got[0].Cron != "0 0 * * *" {
		t.Errorf("schedule: %+v", got)
	}
}

func TestBackupSchedules_DisabledNotListed(t *testing.T) {
	store := testStore(t)
	ss := NewBackupSchedules(store)
	ctx := context.Background()

	ss.UpsertSchedule(ctx, &domain.BackupSchedule{ProjectID: "p1", Cron: "0 0 * * *", Enabled: false})
	got, _ := ss.ListEnabledSchedules(ctx)
	if len(got) != 0 {
		t.Errorf("disabled schedule listed: %+v", got)
	}
}

func TestBackupSchedules_UpsertOverwrites(t *testing.T) {
	store := testStore(t)
	ss := NewBackupSchedules(store)
	ctx := context.Background()

	ss.UpsertSchedule(ctx, &domain.BackupSchedule{ProjectID: "p1", Cron: "0 0 * * *", RetentionDays: 7, Enabled: true})
	ss.UpsertSchedule(ctx, &domain.BackupSchedule{ProjectID: "p1", Cron: "0 12 * * *", RetentionDays: 30, Enabled: true})

	got, _ := ss.ListEnabledSchedules(ctx)
	if len(got) != 1 || got[0].Cron != "0 12 * * *" || got[0].RetentionDays != 30 {
		t.Errorf("after upsert: %+v", got)
	}
}

func TestBackupSchedules_GetReturnsTheScheduleEnabledOrNotAndNilWhenNone(t *testing.T) {
	ss := NewBackupSchedules(testStore(t))
	ctx := context.Background()
	if got, err := ss.GetSchedule(ctx, "p1"); err != nil || got != nil {
		t.Fatalf("no schedule: got %+v, %v", got, err)
	}
	if err := ss.UpsertSchedule(ctx, &domain.BackupSchedule{ProjectID: "p1", Cron: "0 0 * * *", RetentionDays: 3, Enabled: false}); err != nil {
		t.Fatal(err)
	}
	got, err := ss.GetSchedule(ctx, "p1")
	if err != nil || got == nil || got.Cron != "0 0 * * *" || got.RetentionDays != 3 || got.Enabled {
		t.Fatalf("schedule: %+v, %v", got, err)
	}
}
